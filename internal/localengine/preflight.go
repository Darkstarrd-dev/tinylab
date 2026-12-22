package localengine

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/tinylab/tinylab/internal/config"
)

// Preflight checks all target-side prerequisites without starting or stopping
// a process. The optional override map is checked against allowedOverrides.
func Preflight(spec config.EngineSpec, overrideSets ...map[string]string) error {
	if len(overrideSets) > 1 {
		return fmt.Errorf("%w: multiple override maps", ErrPreflight)
	}
	if err := config.ValidateEngineSpec(&spec); err != nil {
		return fmt.Errorf("%w: %v", ErrPreflight, err)
	}
	if len(overrideSets) == 1 {
		if err := validateOverrideKeys(spec.AllowedOverrides, overrideSets[0]); err != nil {
			return fmt.Errorf("%w: %v", ErrPreflight, err)
		}
	}
	normalizeEnginePaths(&spec)
	if info, err := os.Stat(spec.Executable); err != nil {
		return fmt.Errorf("%w: executable %s: %v", ErrPreflight, spec.Executable, err)
	} else if info.IsDir() {
		return fmt.Errorf("%w: executable %s is a directory", ErrPreflight, spec.Executable)
	}
	workingDir := spec.WorkingDir
	if workingDir == "" {
		workingDir, _ = os.Getwd()
	}
	if info, err := os.Stat(workingDir); err != nil {
		return fmt.Errorf("%w: workingDir %s: %v", ErrPreflight, workingDir, err)
	} else if !info.IsDir() {
		return fmt.Errorf("%w: workingDir %s is not a directory", ErrPreflight, workingDir)
	}
	for _, required := range spec.RequiredPaths {
		if _, err := os.Stat(required); err != nil {
			return fmt.Errorf("%w: requiredPath %s: %v", ErrPreflight, required, err)
		}
	}
	return nil
}

func makeLaunch(engineID string, spec config.EngineSpec, opts StartOptions) (LaunchSpec, error) {
	if err := config.ValidateEngineSpec(&spec); err != nil {
		return LaunchSpec{}, fmt.Errorf("%w: %v", ErrPreflight, err)
	}
	wrapper := config.LocalEnginesConfig{Engines: config.EngineMap{engineID: spec}}
	config.FinalizeLocalEngines(&wrapper)
	spec = wrapper.Engines[engineID]
	spec.ID = engineID
	normalizeEnginePaths(&spec)

	profileName := opts.Profile
	if profileName == "" {
		if _, ok := spec.Profiles["default"]; ok {
			profileName = "default"
		}
	}
	profile := config.ProfileSpec{}
	if profileName != "" {
		var ok bool
		profile, ok = spec.Profiles[profileName]
		if !ok {
			return LaunchSpec{}, fmt.Errorf("%w: profile %q is not registered", ErrPreflight, profileName)
		}
	}
	overrides := cloneStringMap(opts.Overrides)
	if overrides == nil {
		overrides = make(map[string]string)
	}
	if opts.ModelID != "" {
		key := "--model"
		if !overrideAllowed(spec.AllowedOverrides, key) {
			key = "model"
		}
		if !overrideAllowed(spec.AllowedOverrides, key) {
			return LaunchSpec{}, fmt.Errorf("%w: modelId requires --model or model in allowedOverrides", ErrPreflight)
		}
		if old, exists := overrides[key]; exists && old != opts.ModelID {
			return LaunchSpec{}, fmt.Errorf("%w: modelId conflicts with override %s", ErrPreflight, key)
		}
		overrides[key] = opts.ModelID
	}
	if err := validateOverrideKeys(spec.AllowedOverrides, overrides); err != nil {
		return LaunchSpec{}, fmt.Errorf("%w: %v", ErrPreflight, err)
	}
	args := make([]string, 0, len(spec.Args)+len(profile.Args))
	args = append(args, spec.Args...)
	args = append(args, profile.Args...)
	args, err := applyOverrides(args, spec.AllowedOverrides, overrides)
	if err != nil {
		return LaunchSpec{}, fmt.Errorf("%w: %v", ErrPreflight, err)
	}
	if err := Preflight(spec, overrides); err != nil {
		return LaunchSpec{}, err
	}
	env := cloneStringMap(spec.Env)
	for key, value := range profile.Env {
		env[key] = value
	}
	return LaunchSpec{
		EngineID:    engineID,
		Engine:      spec,
		ProfileName: profileName,
		Profile:     profile,
		ModelID:     opts.ModelID,
		Args:        args,
		Env:         env,
	}, nil
}

func normalizeEnginePaths(spec *config.EngineSpec) {
	spec.RequiredPaths = append([]string(nil), spec.RequiredPaths...)
	spec.Executable = resolveEnginePath(*spec, spec.Executable)
	if spec.WorkingDir != "" {
		spec.WorkingDir = resolveEnginePath(*spec, spec.WorkingDir)
	}
	for i, path := range spec.RequiredPaths {
		spec.RequiredPaths[i] = resolveEnginePath(*spec, path)
	}
}

func resolveEnginePath(spec config.EngineSpec, path string) string {
	if path == "" {
		return ""
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	base := spec.WorkingDir
	if base == "" {
		absolute, err := filepath.Abs(path)
		if err == nil {
			return absolute
		}
		return filepath.Clean(path)
	}
	absolute, err := filepath.Abs(filepath.Join(base, path))
	if err == nil {
		return absolute
	}
	return filepath.Clean(filepath.Join(base, path))
}

func validateOverrideKeys(allowed []string, overrides map[string]string) error {
	for key := range overrides {
		if !overrideAllowed(allowed, key) {
			return fmt.Errorf("%w: %s", ErrInvalidOverride, key)
		}
	}
	return nil
}

func overrideAllowed(allowed []string, key string) bool {
	for _, candidate := range allowed {
		if candidate == key {
			return true
		}
	}
	return false
}

// applyOverrides replaces existing structured arguments or appends a new
// flag/value pair. It never invokes a shell or interprets argument contents.
func applyOverrides(args []string, allowed []string, overrides map[string]string) ([]string, error) {
	if err := validateOverrideKeys(allowed, overrides); err != nil {
		return nil, err
	}
	out := append([]string(nil), args...)
	keys := make([]string, 0, len(overrides))
	for key := range overrides {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := overrides[key]
		found := false
		skipValue := false
		for i := range out {
			if skipValue {
				skipValue = false
				continue
			}
			switch {
			case out[i] == key:
				if i+1 < len(out) {
					out[i+1] = value
					skipValue = true
				} else {
					out = append(out, value)
				}
				found = true
			case strings.HasPrefix(out[i], key+"="):
				out[i] = key + "=" + value
				found = true
			}
		}
		if !found {
			out = append(out, key, value)
		}
	}
	return out, nil
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}
