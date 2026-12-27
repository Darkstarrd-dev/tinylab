package localtools

import (
	"regexp"
	"strings"

	"github.com/tinylab/tinylab/internal/assistant"
)

// CommandClassification is the deterministic static risk analysis of a shell command.
type CommandClassification struct {
	Catastrophic bool
	Risk         assistant.RiskLevel
	Reason       string
}

var (
	// Catastrophic patterns: always PolicyDeny regardless of policy.
	catastrophicPatterns = []struct {
		re     *regexp.Regexp
		reason string
	}{
		{regexp.MustCompile(`(?i)\b(?:format-volume|diskpart|bcdedit)\b|\bformat(?:\.com)?\s+[a-z]:`), "disk/boot partition manipulation is forbidden"},
		{regexp.MustCompile(`(?i)\b(?:vssadmin|wbadmin)\s+delete\b`), "shadow copy/backup deletion is forbidden"},
		{regexp.MustCompile(`(?i)\bcipher\s+/w\b`), "secure disk wipe is forbidden"},
		{regexp.MustCompile(`(?i)\bdd\s+if=|\bmkfs(?:\.[a-z0-9]+)?\b`), "raw block device write/format is forbidden"},
		{regexp.MustCompile(`(?i)\brm\s+-[a-z]*r[a-z]*f[a-z]*\s+(?:/(?:\s|$|\*)|~(?:\s|$|/)|[a-z]:[/\\](?:\s|$|\*))`), "recursive deletion of root or home directory is forbidden"},
		{regexp.MustCompile(`(?i)\brm\s+-[a-z]*f[a-z]*r[a-z]*\s+(?:/(?:\s|$|\*)|~(?:\s|$|/)|[a-z]:[/\\](?:\s|$|\*))`), "recursive deletion of root or home directory is forbidden"},
		{regexp.MustCompile(`(?i)\b(?:remove-item|ri|del|rd|rmdir)\b.*\b(?:[a-z]:[/\\](?:["'\s]|$)|\$env:userprofile\b|\$home\b)`), "deletion targeting drive root or user home is forbidden"},
		{regexp.MustCompile(`(?i)\b(?:shutdown|restart-computer|stop-computer|reboot|poweroff|halt)\b`), "system shutdown/restart is forbidden"},
		{regexp.MustCompile(`:\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`), "fork bomb is forbidden"},

		// Remote download-and-execute / obfuscated execution.
		{regexp.MustCompile(`(?i)(?:^|\s)-(?:e|en|enc|enco|encod|encode|encoded|encodedc|encodedco|encodedcom|encodedcomm|encodedcomma|encodedcomman|encodedcommand)\s+[A-Za-z0-9+/=]{8,}`), "PowerShell EncodedCommand obfuscation is forbidden"},
		{regexp.MustCompile(`(?i)(?:\b(?:invoke-webrequest|iwr|irm|invoke-restmethod|curl|wget)\b|downloadstring)[\s\S]*(?:\b(?:invoke-expression|iex)\b|\|\s*(?:sh|bash|zsh|pwsh|powershell)\b)`), "remote script download-and-execute is forbidden"},
		{regexp.MustCompile(`(?i)\b(?:invoke-expression|iex)\b[\s\S]*(?:\b(?:invoke-webrequest|iwr|irm|invoke-restmethod|curl|wget)\b|downloadstring)`), "remote script download-and-execute is forbidden"},
		{regexp.MustCompile(`(?i)\bcertutil\b.*-urlcache\b`), "certutil remote download is forbidden"},
		{regexp.MustCompile(`(?i)\bbitsadmin\b.*/transfer\b`), "bitsadmin remote transfer is forbidden"},
		{regexp.MustCompile(`(?i)\bmshta\b`), "mshta script execution is forbidden"},
		{regexp.MustCompile(`(?i)\bregsvr32\b.*/i:http`), "regsvr32 remote scriptlet execution is forbidden"},
		{regexp.MustCompile(`(?i)\brundll32\b.*javascript:`), "rundll32 javascript execution is forbidden"},

		// Direct references to hard-blocked credential artifacts in command text.
		{regexp.MustCompile(`(?i)(?:jethub[/\\]key|credentials\.json|config\.yaml|\.ssh[/\\]id_|system32[/\\]config[/\\]sam|ntds\.dit)`), "command references protected credential or config asset"},
	}

	// Destructive patterns: require confirmation even in auto policy (unless explicitly disabled).
	destructivePatterns = []struct {
		re     *regexp.Regexp
		reason string
	}{
		{regexp.MustCompile(`(?i)(?:^|[\s;|&(])(?:rm|del|erase|rmdir|rd|remove-item|ri|unlink|shred)(?:$|\s)`), "file or directory deletion command"},
		{regexp.MustCompile(`(?i)\bgit\s+push\b.*(?:--force\b|--force-with-lease\b|\s-f\b)`), "git force push rewrites remote history"},
		{regexp.MustCompile(`(?i)\bgit\s+reset\s+--hard\b`), "git reset --hard discards uncommitted changes"},
		{regexp.MustCompile(`(?i)\bgit\s+clean\b.*-[a-z]*f`), "git clean -f deletes untracked files"},
		{regexp.MustCompile(`(?i)\bgit\s+checkout\s+--\s+\.`), "git checkout -- . discards working tree changes"},
		{regexp.MustCompile(`(?i)\bgit\s+branch\s+-D\b`), "git branch -D force-deletes a branch"},
		{regexp.MustCompile(`(?i)(?:^|[\s;|&(])(?:taskkill|stop-process|kill|pkill|killall)(?:$|\s)`), "process termination command"},
		{regexp.MustCompile(`(?i)\breg(?:\.exe)?\s+(?:add|delete|import)\b`), "Windows registry modification"},
		{regexp.MustCompile(`(?i)\b(?:new-itemproperty|remove-itemproperty|set-itemproperty)\b`), "PowerShell item property / registry modification"},
		{regexp.MustCompile(`(?i)\b(?:sc\.exe|new-service|stop-service|set-service|remove-service)\b`), "system service modification"},
		{regexp.MustCompile(`(?i)(?:^|[\s;|&(])(?:icacls|takeown|chmod|chown)(?:$|\s)`), "file permission or ownership modification"},
		{regexp.MustCompile(`(?i)\bnet\s+(?:user|localgroup)\b`), "system user or group modification"},
	}

	// Shell metacharacters / redirection / grouping / script blocks / expansion that disqualify RiskRead (fail-closed -> RiskWrite).
	reShellMeta = regexp.MustCompile(`[|;&<>(){}` + "`" + `\r\n]|\$\(|@\(|(?i)\$env:|%[A-Za-z_][A-Za-z0-9_]*%`)

	// Explicit write cmdlets / in-place flags.
	reWriteCmdlet = regexp.MustCompile(`(?i)\b(?:out-file|set-content|add-content|tee-object)\b|\bsed\s+-i\b`)

	// Sensitive filename token fragments forbidden in read-only shell arguments.
	reSensitiveArgToken = regexp.MustCompile(`(?i)(?:^|[/\\])(?:\.env(?:\.|$)|config\.yaml|state\.yaml|credentials\.json|id_rsa|id_ed25519|id_ecdsa|\.npmrc|\.pypirc|\.netrc|\.git-credentials|.*\.pem$|.*\.key$|.*\.pfx$|.*\.p12$|.*\.kdbx$)`)

	// Parent directory traversal path segment (blocks "..", "../foo", "foo/..", "foo/../bar" without false-positiving Go wildcards like "./...").
	reParentTraversal = regexp.MustCompile(`(?:^|[/\\])\.\.(?:[/\\]|$)`)
)

// ClassifyCommand performs deterministic, fail-closed static risk classification
// on a shell command string.
func ClassifyCommand(rawCmd string) CommandClassification {
	cmd := strings.TrimSpace(rawCmd)
	if cmd == "" {
		return CommandClassification{
			Catastrophic: true,
			Risk:         assistant.RiskDestructive,
			Reason:       "empty command",
		}
	}

	normCmd, obfuscated := normalizeObfuscation(cmd)

	// 1. Catastrophic hard deny (check both raw and de-obfuscated command).
	for _, p := range catastrophicPatterns {
		if p.re.MatchString(cmd) || (normCmd != cmd && p.re.MatchString(normCmd)) {
			return CommandClassification{
				Catastrophic: true,
				Risk:         assistant.RiskDestructive,
				Reason:       p.reason,
			}
		}
	}

	// 2. Destructive patterns (check both raw and de-obfuscated command).
	for _, p := range destructivePatterns {
		if p.re.MatchString(cmd) || (normCmd != cmd && p.re.MatchString(normCmd)) {
			return CommandClassification{
				Risk:   assistant.RiskDestructive,
				Reason: p.reason,
			}
		}
	}

	// 2b. Backtick / zero-width / control-char obfuscation escalates to at least RiskDestructive
	// so auto policy never silently executes obfuscated commands.
	if obfuscated {
		return CommandClassification{
			Risk:   assistant.RiskDestructive,
			Reason: "obfuscated shell command (backtick or control/zero-width characters)",
		}
	}

	// 3. Any shell metacharacter, pipe, chaining, redirection, subexpression, or
	// env expansion immediately disqualifies RiskRead -> fail-closed RiskWrite.
	if reShellMeta.MatchString(cmd) || reWriteCmdlet.MatchString(cmd) {
		return CommandClassification{
			Risk:   assistant.RiskWrite,
			Reason: "compound, piped, redirected, or expanded shell command",
		}
	}

	// 4. Strict read-only allowlist check (zero metacharacters, exact command, safe args).
	tokens, ok := splitSimpleTokens(cmd)
	if !ok || len(tokens) == 0 {
		return CommandClassification{
			Risk:   assistant.RiskWrite,
			Reason: "unquoted or complex shell syntax",
		}
	}

	if isStrictReadOnlyCommand(tokens) {
		return CommandClassification{
			Risk:   assistant.RiskRead,
			Reason: "read-only workspace inspection command",
		}
	}

	// Default fail-closed fallback: RiskWrite.
	return CommandClassification{
		Risk:   assistant.RiskWrite,
		Reason: "general shell command",
	}
}

// splitSimpleTokens splits a metacharacter-free command into tokens supporting
// basic single/double quotes. Unclosed quotes fail closed (ok = false).
func splitSimpleTokens(s string) ([]string, bool) {
	var tokens []string
	var cur strings.Builder
	inToken := false
	var quote rune
	for _, r := range s {
		if quote != 0 {
			if r == quote {
				quote = 0
				continue
			}
			cur.WriteRune(r)
			continue
		}
		switch r {
		case '\'', '"':
			quote = r
			inToken = true
		case ' ', '\t':
			if inToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if inToken {
		tokens = append(tokens, cur.String())
	}
	return tokens, true
}

func isStrictReadOnlyCommand(tokens []string) bool {
	if len(tokens) == 0 {
		return false
	}
	// First check all non-flag arguments for path escapes or sensitive filenames.
	if !allArgsSafeForReadOnly(tokens[1:]) {
		return false
	}

	head := strings.ToLower(tokens[0])
	switch head {
	case "pwd", "get-location", "gl", "ls", "dir", "get-childitem", "gci",
		"which", "where.exe", "get-command":
		return true

	case "git":
		return isStrictReadOnlyGit(tokens[1:])

	case "go":
		return isStrictReadOnlyGo(tokens[1:])

	case "node", "npm", "bun", "python", "python3", "rustc":
		if len(tokens) == 2 {
			arg := strings.ToLower(tokens[1])
			return arg == "-v" || arg == "--version"
		}
		return false

	default:
		return false
	}
}

func isStrictReadOnlyGit(args []string) bool {
	if len(args) == 0 {
		return false
	}
	// Reject global git flags that alter repo path/config or execute hooks (e.g. -C, -c, --git-dir).
	if strings.HasPrefix(args[0], "-") {
		return false
	}
	sub := strings.ToLower(args[0])
	rest := args[1:]
	switch sub {
	case "status", "log", "show", "rev-parse":
		return true
	case "branch":
		for _, a := range rest {
			low := strings.ToLower(a)
			if low == "-d" || low == "-m" || low == "-c" ||
				strings.HasPrefix(low, "--delete") ||
				strings.HasPrefix(low, "--move") ||
				strings.HasPrefix(low, "--copy") ||
				strings.HasPrefix(low, "--set-upstream") ||
				strings.HasPrefix(low, "--unset-upstream") ||
				strings.HasPrefix(low, "--edit-description") {
				return false
			}
			// Reject creating a new branch (positional arg without leading '-')
			if !strings.HasPrefix(a, "-") {
				return false
			}
		}
		return true
	case "diff":
		for _, a := range rest {
			low := strings.ToLower(a)
			if low == "--no-index" || strings.HasPrefix(low, "--output") || low == "-o" {
				return false
			}
		}
		return true
	case "remote":
		if len(rest) == 0 {
			return true
		}
		return len(rest) == 1 && (rest[0] == "-v" || rest[0] == "--verbose")
	default:
		return false
	}
}

func allArgsSafeForReadOnly(args []string) bool {
	for _, a := range args {
		if a == "" {
			continue
		}
		// Reject path traversal segments, drive letters, UNC/backslash escapes, root paths, or home expansion.
		if reParentTraversal.MatchString(a) ||
			strings.ContainsRune(a, ':') ||
			strings.HasPrefix(a, "/") ||
			strings.HasPrefix(a, `\`) ||
			strings.HasPrefix(a, "~") ||
			strings.Contains(a, `\\`) {
			return false
		}
		if reSensitiveArgToken.MatchString(a) {
			return false
		}
	}
	return true
}

// isStrictReadOnlyGo allows only read-only go subcommands and blocks
// executable/mutating flags such as -toolexec, -exec, or go env -w/-u.
func isStrictReadOnlyGo(args []string) bool {
	if len(args) == 0 {
		return false
	}
	sub := strings.ToLower(args[0])
	rest := args[1:]
	switch sub {
	case "version":
		return len(rest) == 0
	case "env":
		for _, a := range rest {
			low := strings.ToLower(a)
			if low == "-w" || low == "-u" || strings.HasPrefix(low, "-w=") || strings.HasPrefix(low, "-u=") {
				return false
			}
		}
		return true
	case "list":
		for _, a := range rest {
			low := strings.ToLower(a)
			if low == "-toolexec" || strings.HasPrefix(low, "-toolexec=") ||
				low == "--toolexec" || strings.HasPrefix(low, "--toolexec=") ||
				low == "-exec" || strings.HasPrefix(low, "-exec=") ||
				low == "--exec" || strings.HasPrefix(low, "--exec=") {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// normalizeObfuscation strips PowerShell backtick escape characters, zero-width
// characters, and unexpected control characters so catastrophic/destructive
// patterns cannot be bypassed via obfuscation. Returns (normalized, obfuscated).
func normalizeObfuscation(cmd string) (string, bool) {
	var b strings.Builder
	b.Grow(len(cmd))
	obfuscated := false
	for _, r := range cmd {
		switch {
		case r == '`':
			obfuscated = true
			continue
		case r == '\u200B' || r == '\u200C' || r == '\u200D' || r == '\u2060' || r == '\uFEFF' || r == '\u00AD':
			obfuscated = true
			continue
		case (r < 0x20 && r != '\t' && r != '\n' && r != '\r') || r == 0x7F:
			obfuscated = true
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String(), obfuscated
}
