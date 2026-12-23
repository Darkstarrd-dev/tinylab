package config

import (
	"fmt"
	"net"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	DefaultLocalEngineStartTimeoutSec = 60
	// LocalEngineProviderID is the unified synthetic provider ID & prefix for
	// all registered local engines (invoked as "localengine/<engineId>").
	LocalEngineProviderID = "localengine"
)

// LocalEnginesConfig is the optional local-engine section of config.yaml.
// Engines is keyed by engine ID. The YAML decoder also accepts a sequence of
// EngineSpec values with id fields, which makes hand-written configs less
// error-prone without changing the persisted map representation.
type LocalEnginesConfig struct {
	Enabled bool      `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Engines EngineMap `yaml:"engines,omitempty" json:"engines,omitempty"`
}

// EngineMap is a collection of engine specifications keyed by engine ID.
type EngineMap map[string]EngineSpec

// ProfileMap is a collection of named launch profiles.
type ProfileMap map[string]ProfileSpec

// EngineSpec describes one binary and its structured launch parameters. Args
// and ProfileSpec.Args are slices, never a cmd/powershell command string.
type EngineSpec struct {
	ID               string            `yaml:"id,omitempty" json:"id,omitempty"`
	Enabled          *bool             `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Executable       string            `yaml:"executable,omitempty" json:"executable,omitempty"`
	WorkingDir       string            `yaml:"workingDir,omitempty" json:"workingDir,omitempty"`
	ProviderID       string            `yaml:"providerId,omitempty" json:"providerId,omitempty"`
	UpstreamModel    string            `yaml:"upstreamModel,omitempty" json:"upstreamModel,omitempty"`
	ExclusiveGroup   string            `yaml:"exclusiveGroup,omitempty" json:"exclusiveGroup,omitempty"`
	Host             string            `yaml:"host,omitempty" json:"host,omitempty"`
	Port             int               `yaml:"port,omitempty" json:"port,omitempty"`
	Env              map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	HealthCheck      HealthCheckSpec   `yaml:"healthCheck,omitempty" json:"healthCheck,omitempty"`
	AllowedOverrides []string          `yaml:"allowedOverrides,omitempty" json:"allowedOverrides,omitempty"`
	Profiles         ProfileMap        `yaml:"profiles,omitempty" json:"profiles,omitempty"`
	RequiredPaths    []string          `yaml:"requiredPaths,omitempty" json:"requiredPaths,omitempty"`
	StartTimeoutSec  int               `yaml:"startTimeoutSec,omitempty" json:"startTimeoutSec,omitempty"`
	Args             []string          `yaml:"args,omitempty" json:"args,omitempty"`
}

// IsEnabled reports whether this engine is enabled for gateway access and
// startup. Omitted (nil) defaults to true for backward compatibility.
func (e EngineSpec) IsEnabled() bool {
	return e.Enabled == nil || *e.Enabled
}

// ProfileSpec contains launch arguments and environment additions for a named
// profile. Profile arguments are appended to EngineSpec.Args.
type ProfileSpec struct {
	Name string            `yaml:"name,omitempty" json:"name,omitempty"`
	Args []string          `yaml:"args,omitempty" json:"args,omitempty"`
	Env  map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
}

// HealthCheckSpec configures a loopback-only HTTP or TCP readiness probe.
// Type defaults to http when Path is set and tcp otherwise.
type HealthCheckSpec struct {
	Type           string `yaml:"type,omitempty" json:"type,omitempty"`
	Path           string `yaml:"path,omitempty" json:"path,omitempty"`
	TimeoutSec     int    `yaml:"timeoutSec,omitempty" json:"timeoutSec,omitempty"`
	IntervalMs     int    `yaml:"intervalMs,omitempty" json:"intervalMs,omitempty"`
	ExpectedStatus int    `yaml:"expectedStatus,omitempty" json:"expectedStatus,omitempty"`
}

// UnmarshalYAML accepts both the canonical {engines: ...} form and a direct
// engine-ID map. Unknown fields in the canonical form still go through the
// strict config decoder.
func (c *LocalEnginesConfig) UnmarshalYAML(node *yaml.Node) error {
	if node == nil || node.Tag == "!!null" {
		*c = LocalEnginesConfig{}
		return nil
	}
	if node.Kind == yaml.SequenceNode {
		var list []EngineSpec
		if err := node.Decode(&list); err != nil {
			return err
		}
		return c.setEngineList(list)
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("localEngines must be a mapping or a sequence")
	}
	canonical := false
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i].Value
		if key == "engines" || (key == "enabled" && node.Content[i+1].Tag == "!!bool") {
			canonical = true
			break
		}
	}
	if canonical {
		if err := checkYAMLFields(node, map[string]bool{"engines": true, "enabled": true}); err != nil {
			return err
		}
		type plain LocalEnginesConfig
		var decoded plain
		if err := node.Decode(&decoded); err != nil {
			return err
		}
		*c = LocalEnginesConfig(decoded)
		return nil
	}
	var engines EngineMap
	if err := node.Decode(&engines); err != nil {
		return err
	}
	c.Engines = engines
	return nil
}

func (c *LocalEnginesConfig) setEngineList(list []EngineSpec) error {
	engines := make(EngineMap, len(list))
	for _, spec := range list {
		if spec.ID == "" {
			return fmt.Errorf("local engine id is required")
		}
		if _, exists := engines[spec.ID]; exists {
			return fmt.Errorf("duplicate local engine id %q", spec.ID)
		}
		engines[spec.ID] = spec
	}
	c.Engines = engines
	return nil
}

// UnmarshalYAML accepts either an ID-keyed mapping or a sequence with id
// fields. Sequence form is normalized to the same map used by the manager.
func (m *EngineMap) UnmarshalYAML(node *yaml.Node) error {
	if node == nil || node.Tag == "!!null" {
		*m = nil
		return nil
	}
	if node.Kind == yaml.SequenceNode {
		var list []EngineSpec
		if err := node.Decode(&list); err != nil {
			return err
		}
		engines := make(EngineMap, len(list))
		for _, spec := range list {
			if spec.ID == "" {
				return fmt.Errorf("local engine id is required")
			}
			if _, exists := engines[spec.ID]; exists {
				return fmt.Errorf("duplicate local engine id %q", spec.ID)
			}
			engines[spec.ID] = spec
		}
		*m = engines
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("engines must be a mapping or a sequence")
	}
	var decoded map[string]EngineSpec
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	engines := make(EngineMap, len(decoded))
	for id, spec := range decoded {
		if spec.ID != "" && spec.ID != id {
			return fmt.Errorf("local engine id %q does not match map key %q", spec.ID, id)
		}
		spec.ID = id
		engines[id] = spec
	}
	*m = engines
	return nil
}

// UnmarshalYAML accepts either a profile-name mapping or a sequence with name
// fields. The canonical persisted form remains a mapping.
func (m *ProfileMap) UnmarshalYAML(node *yaml.Node) error {
	if node == nil || node.Tag == "!!null" {
		*m = nil
		return nil
	}
	if node.Kind == yaml.SequenceNode {
		var list []ProfileSpec
		if err := node.Decode(&list); err != nil {
			return err
		}
		profiles := make(ProfileMap, len(list))
		for _, profile := range list {
			if profile.Name == "" {
				return fmt.Errorf("local engine profile name is required")
			}
			if _, exists := profiles[profile.Name]; exists {
				return fmt.Errorf("duplicate local engine profile %q", profile.Name)
			}
			profiles[profile.Name] = profile
		}
		*m = profiles
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("profiles must be a mapping or a sequence")
	}
	var decoded map[string]ProfileSpec
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	profiles := make(ProfileMap, len(decoded))
	for name, profile := range decoded {
		if profile.Name != "" && profile.Name != name {
			return fmt.Errorf("profile name %q does not match map key %q", profile.Name, name)
		}
		profile.Name = name
		profiles[name] = profile
	}
	*m = profiles
	return nil
}

// UnmarshalYAML keeps strict field checking even when YAML decoding passes
// through one of the collection unmarshallers above.
func (e *EngineSpec) UnmarshalYAML(node *yaml.Node) error {
	if err := checkYAMLFields(node, map[string]bool{
		"id": true, "enabled": true, "executable": true, "workingDir": true,
		"providerId": true, "upstreamModel": true, "exclusiveGroup": true,
		"host": true, "port": true, "env": true, "healthCheck": true,
		"allowedOverrides": true, "profiles": true, "requiredPaths": true,
		"startTimeoutSec": true, "args": true,
	}); err != nil {
		return err
	}
	type plain EngineSpec
	var decoded plain
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*e = EngineSpec(decoded)
	return nil
}

func (p *ProfileSpec) UnmarshalYAML(node *yaml.Node) error {
	if err := checkYAMLFields(node, map[string]bool{"name": true, "args": true, "env": true}); err != nil {
		return err
	}
	type plain ProfileSpec
	var decoded plain
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*p = ProfileSpec(decoded)
	return nil
}

func (h *HealthCheckSpec) UnmarshalYAML(node *yaml.Node) error {
	if err := checkYAMLFields(node, map[string]bool{
		"type": true, "path": true, "timeoutSec": true, "intervalMs": true,
		"expectedStatus": true,
	}); err != nil {
		return err
	}
	type plain HealthCheckSpec
	var decoded plain
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*h = HealthCheckSpec(decoded)
	return nil
}

func checkYAMLFields(node *yaml.Node, allowed map[string]bool) error {
	if node == nil || node.Tag == "!!null" {
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i].Value
		if !allowed[key] {
			return fmt.Errorf("field %s not found in local engine specification", key)
		}
	}
	return nil
}

// ValidateLocalEngines performs strict validation of the optional section.
// Zero host and timeout values are allowed here because finalizeConfig fills
// their defaults; port is deliberately required and never defaults to a real
// engine port such as 8080.
func ValidateLocalEngines(c *LocalEnginesConfig) error {
	if c == nil {
		return nil
	}
	ids := make([]string, 0, len(c.Engines))
	for id := range c.Engines {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		spec := c.Engines[id]
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("local engine id is empty")
		}
		if spec.ID != "" && spec.ID != id {
			return fmt.Errorf("local engine %q has mismatched id %q", id, spec.ID)
		}
		if err := ValidateEngineSpec(&spec); err != nil {
			return fmt.Errorf("local engine %q: %w", id, err)
		}
	}
	return nil
}

// ValidateEngineSpec validates one engine without touching the filesystem.
// Filesystem existence is a preflight concern in internal/localengine.
func ValidateEngineSpec(spec *EngineSpec) error {
	if spec == nil {
		return fmt.Errorf("engine spec is nil")
	}
	if strings.TrimSpace(spec.Executable) == "" {
		return fmt.Errorf("executable is required")
	}
	if err := validateNoNUL("executable", spec.Executable); err != nil {
		return err
	}
	if err := validateNoNUL("workingDir", spec.WorkingDir); err != nil {
		return err
	}
	if spec.Port == 0 {
		return fmt.Errorf("port is required")
	}
	if err := validatePort(spec.Port); err != nil {
		return err
	}
	if spec.Host != "" && !isLoopbackHost(spec.Host) {
		return fmt.Errorf("host %q is not loopback", spec.Host)
	}
	if spec.StartTimeoutSec < 0 {
		return fmt.Errorf("startTimeoutSec must not be negative")
	}
	if err := validateEnv("env", spec.Env); err != nil {
		return err
	}
	for _, arg := range spec.Args {
		if err := validateNoNUL("args", arg); err != nil {
			return err
		}
	}
	for _, path := range spec.RequiredPaths {
		if strings.TrimSpace(path) == "" {
			return fmt.Errorf("requiredPaths contains an empty path")
		}
		if err := validateNoNUL("requiredPaths", path); err != nil {
			return err
		}
	}
	seenOverrides := make(map[string]struct{}, len(spec.AllowedOverrides))
	for _, override := range spec.AllowedOverrides {
		if strings.TrimSpace(override) == "" || strings.ContainsAny(override, "= \t\r\n\x00") {
			return fmt.Errorf("invalid allowedOverrides entry %q", override)
		}
		if _, exists := seenOverrides[override]; exists {
			return fmt.Errorf("duplicate allowedOverrides entry %q", override)
		}
		seenOverrides[override] = struct{}{}
	}
	hc := spec.HealthCheck
	if hc.Type != "" && hc.Type != "http" && hc.Type != "tcp" {
		return fmt.Errorf("healthCheck.type must be http or tcp")
	}
	if hc.Type == "tcp" && hc.Path != "" {
		return fmt.Errorf("healthCheck.path is only valid for http")
	}
	if hc.Path != "" && (!strings.HasPrefix(hc.Path, "/") || strings.Contains(hc.Path, "://")) {
		return fmt.Errorf("healthCheck.path must be an absolute URL path")
	}
	if hc.TimeoutSec < 0 || hc.IntervalMs < 0 {
		return fmt.Errorf("healthCheck timeouts must not be negative")
	}
	if hc.ExpectedStatus != 0 && (hc.ExpectedStatus < 100 || hc.ExpectedStatus > 599) {
		return fmt.Errorf("healthCheck.expectedStatus must be 100-599")
	}
	profileNames := make([]string, 0, len(spec.Profiles))
	for name := range spec.Profiles {
		profileNames = append(profileNames, name)
	}
	sort.Strings(profileNames)
	for _, name := range profileNames {
		profile := spec.Profiles[name]
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("profile name is empty")
		}
		if profile.Name != "" && profile.Name != name {
			return fmt.Errorf("profile %q has mismatched name %q", name, profile.Name)
		}
		if err := validateEnv("profiles."+name+".env", profile.Env); err != nil {
			return err
		}
		for _, arg := range profile.Args {
			if err := validateNoNUL("profile args", arg); err != nil {
				return err
			}
		}
	}
	return nil
}

// FinalizeLocalEngines fills only zero values. It never chooses a real
// engine port or executable, so an old config remains inert.
func FinalizeLocalEngines(c *LocalEnginesConfig) {
	if c == nil {
		return
	}
	for id, spec := range c.Engines {
		if spec.ID == "" {
			spec.ID = id
		}
		if spec.Host == "" {
			spec.Host = "127.0.0.1"
		}
		if spec.StartTimeoutSec == 0 {
			spec.StartTimeoutSec = DefaultLocalEngineStartTimeoutSec
		}
		if spec.HealthCheck.Type == "" {
			if spec.HealthCheck.Path != "" {
				spec.HealthCheck.Type = "http"
			} else {
				spec.HealthCheck.Type = "tcp"
			}
		}
		if spec.HealthCheck.TimeoutSec == 0 {
			spec.HealthCheck.TimeoutSec = 5
		}
		if spec.HealthCheck.IntervalMs == 0 {
			spec.HealthCheck.IntervalMs = 200
		}
		if spec.HealthCheck.ExpectedStatus == 0 {
			spec.HealthCheck.ExpectedStatus = 200
		}
		c.Engines[id] = spec
	}
}

func validateEnv(field string, env map[string]string) error {
	for key, value := range env {
		if strings.TrimSpace(key) == "" || strings.ContainsAny(key, "=\x00") {
			return fmt.Errorf("%s contains invalid key %q", field, key)
		}
		if err := validateNoNUL(field+" value", value); err != nil {
			return err
		}
	}
	return nil
}

func validateNoNUL(field, value string) error {
	if strings.ContainsRune(value, '\x00') {
		return fmt.Errorf("%s contains NUL", field)
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
