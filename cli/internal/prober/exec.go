package prober

import (
	"context"
	"os/exec"
	"time"
)

func runCmd(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	return string(out), err
}

func lookPath(name string) (string, error) {
	return exec.LookPath(name)
}
