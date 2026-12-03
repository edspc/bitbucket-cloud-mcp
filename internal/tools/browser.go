package tools

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"slices"
	"strings"
)

func openSystemBrowser(ctx context.Context, target string) error {
	var opener string
	switch runtime.GOOS {
	case "darwin":
		opener = "/usr/bin/open"
	case "linux":
		opener = "xdg-open"
	default:
		return errors.New("system browser is unsupported on this platform")
	}
	cmd := exec.CommandContext(ctx, opener, target)
	cmd.Env = slices.DeleteFunc(cmd.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "BITBUCKET_API_TOKEN=")
	})
	return cmd.Run()
}
