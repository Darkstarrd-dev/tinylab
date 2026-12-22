//go:build !windows

package localengine

import "context"

func defaultStarter() Starter {
	return StarterFunc(func(context.Context, LaunchSpec) (Process, error) {
		return nil, ErrUnsupportedPlatform
	})
}
