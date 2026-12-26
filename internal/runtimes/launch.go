package runtimes

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"

	"github.com/desklet-io/desklet/internal/proc"
)

const (
	accessKey      = "access"
	accessComputer = "computer"
)

type Options struct {
	Mode    string
	Model   string
	Effort  string
	Payment Payment
	Ignored []string
}

func (d Detected) Command(home, tmp string) (*exec.Cmd, error) {
	if !d.Runnable() {
		return nil, fmt.Errorf("%s cannot run: %s", d.Spec.Name, d.Problem)
	}
	cmd := proc.Command(context.Background(), d.Launch[0], d.Launch[1:]...)
	cmd.Env = d.Spec.RunEnv(d.env, home, d.Program, tmp)
	return cmd, nil
}

func (d Detected) ProtectedCommand(p Protected) (*exec.Cmd, error) {
	if !d.Runnable() {
		return nil, fmt.Errorf("%s cannot run: %s", d.Spec.Name, d.Problem)
	}
	// the sandbox exposes only resolved install roots, so a PATH symlink would not exist inside it
	p.Program = resolvedPath(d.Program)
	cmd := proc.Command(context.Background(), resolvedPath(d.Launch[0]), d.Launch[1:]...)
	cmd.Env = d.Spec.ProtectedRunEnv(d.env, p)
	return cmd, nil
}

func resolvedPath(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return path
	}
	if target := shimTarget(resolved); target != "" {
		return target
	}
	return resolved
}

func (d Detected) ProtectedVersionCommand(ctx context.Context, home, tmp string) *exec.Cmd {
	program := resolvedPath(d.Program)
	cmd := proc.Command(ctx, program, d.Spec.VersionArgs...)
	cmd.Env = d.Spec.ProtectedRunEnv(d.env, Protected{Home: home, Temp: tmp, Program: program})
	return cmd
}

func (s Spec) LoginCommand(ctx context.Context, env []string, home string, args []string) (*exec.Cmd, error) {
	return s.signInCommand(ctx, env, home, append(slices.Clone(s.LoginArgs), args...))
}

func (s Spec) PlanCommand(ctx context.Context, env []string, home string) (*exec.Cmd, error) {
	return s.signInCommand(ctx, env, home, s.Plan.Args)
}

func (s Spec) signInCommand(ctx context.Context, env []string, home string, args []string) (*exec.Cmd, error) {
	program, ok := lookPath(s.Program, env)
	if !ok {
		return nil, fmt.Errorf("%s is not installed", s.Name)
	}
	if err := prepareHome(s, home, s.prefs(env)); err != nil {
		return nil, err
	}

	cmd := proc.Command(ctx, program, args...)
	cmd.Env = s.LoginEnv(env, home, program)
	return cmd, nil
}

func FullAccess(opts map[string]any) (bool, error) {
	v, ok := opts[accessKey]
	if !ok {
		return false, nil
	}
	if v != accessComputer {
		return false, fmt.Errorf("unknown access %v", v)
	}
	return true, nil
}

func (s Spec) Options(opts map[string]any, protected bool) (Options, error) {
	if _, err := FullAccess(opts); err != nil {
		return Options{}, err
	}

	var out Options
	for key, v := range opts {
		switch {
		case key == accessKey:
		case key == "mode" && protected && s.ProtectedModeFixed:
			out.Ignored = append(out.Ignored, key)
		case key == "mode":
			mode, ok := v.(string)
			if !ok || !slices.Contains(s.Modes, mode) && !slices.Contains(s.ProtectedModes, mode) {
				return Options{}, fmt.Errorf("%s does not allow the mode %v", s.Name, v)
			}
			out.Mode = mode
		case key == "model":
			model, ok := v.(string)
			if !ok {
				return Options{}, errors.New("the model must be text")
			}
			out.Model = model
		case key == "effort":
			effort, ok := v.(string)
			if !ok {
				return Options{}, errors.New("the effort must be text")
			}
			out.Effort = effort
		case key == "payment":
			payment, ok := v.(string)
			if !ok {
				return Options{}, errors.New("the payment must be text")
			}
			out.Payment = Payment(payment)
		default:
			out.Ignored = append(out.Ignored, key)
		}
	}
	slices.Sort(out.Ignored)
	return out, nil
}
