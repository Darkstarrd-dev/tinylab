package localtools

import (
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/tinylab/tinylab/internal/logredact"
)

var (
	reSensitiveEnvName = regexp.MustCompile(`(?i)(API[_-]?KEY|SECRET|TOKEN|PASSWORD|PASSWD|PASSPHRASE|PRIVATE[_-]?KEY|ACCESS[_-]?KEY|CREDENTIAL|COOKIE|SESSION|AUTH|TINYLAB_.*KEY|HARNESS_TOKEN)`)

	reGitHubPAT     = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,})\b`)
	reGoogleAPIKey  = regexp.MustCompile(`\bAIza[0-9A-Za-z\-_]{35}\b`)
	reAWSAccessKey  = regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)
	reSlackToken    = regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`)
	reStripeLiveKey = regexp.MustCompile(`\brk_live_[A-Za-z0-9]{16,}\b`)
	reHFToken       = regexp.MustCompile(`\bhf_[A-Za-z0-9]{20,}\b`)
	rePEMPrivateKey = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
)

// IsSensitiveEnvKey reports whether an environment variable name should be
// stripped from local_shell child processes.
func IsSensitiveEnvKey(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return true
	}
	return reSensitiveEnvName.MatchString(name)
}

// BuildSanitizedEnv returns a deduplicated, sorted environment slice derived
// from os.Environ() with all credential/secret variables stripped and safe
// non-interactive overrides (extra) applied.
func BuildSanitizedEnv(extra map[string]string) []string {
	return BuildSanitizedEnvFrom(os.Environ(), extra)
}

// BuildSanitizedEnvFrom is the testable core of BuildSanitizedEnv.
func BuildSanitizedEnvFrom(base []string, extra map[string]string) []string {
	entries := make(map[string]string, len(base)+len(extra))
	for _, entry := range base {
		k, _, ok := strings.Cut(entry, "=")
		if !ok || k == "" {
			continue
		}
		if IsSensitiveEnvKey(k) {
			continue
		}
		entries[strings.ToUpper(k)] = entry
	}
	// Default non-interactive opt-out; callers may override via extra.
	entries["POWERSHELL_TELEMETRY_OPTOUT"] = "POWERSHELL_TELEMETRY_OPTOUT=1"
	for k, v := range extra {
		k = strings.TrimSpace(k)
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, '\x00') {
			continue
		}
		entries[strings.ToUpper(k)] = k + "=" + v
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, entries[k])
	}
	return out
}

// RedactLocalOutput masks credentials, tokens, API keys, and PEM private keys
// before returning local tool output to the LLM or saving overflow logs.
func RedactLocalOutput(s string) string {
	if s == "" {
		return ""
	}
	out := logredact.RedactText(s)
	out = rePEMPrivateKey.ReplaceAllString(out, "[REDACTED PRIVATE KEY]")
	out = reGitHubPAT.ReplaceAllString(out, logredact.MaskedValue)
	out = reGoogleAPIKey.ReplaceAllString(out, logredact.MaskedValue)
	out = reAWSAccessKey.ReplaceAllString(out, logredact.MaskedValue)
	out = reSlackToken.ReplaceAllString(out, logredact.MaskedValue)
	out = reStripeLiveKey.ReplaceAllString(out, logredact.MaskedValue)
	out = reHFToken.ReplaceAllString(out, logredact.MaskedValue)
	return out
}
