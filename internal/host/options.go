package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/desklet-io/desklet/internal/acp"
	"github.com/desklet-io/desklet/internal/runtimes"
)

const noChoice = "default"

const (
	textOptions = "The agent's settings are not valid: %s."
	textMode    = "%s could not switch to the mode %s: %s."
	textModel   = "%s could not switch to the model %s: %s."
	textEffort  = "%s could not set the effort %s: %s."

	statusModel  = "Model: %s"
	statusEffort = ", effort: %s"
)

func (r *runner) options() (runtimes.Options, error) {
	opts, err := r.rt.Spec.Options(r.start.Agent.Options, r.protected)
	if err != nil {
		return runtimes.Options{}, failf(textOptions, err.Error())
	}
	if len(opts.Ignored) > 0 {
		r.log.Info("ignored unknown agent options", "keys", opts.Ignored)
	}
	return opts, nil
}

func (r *runner) applyOptions(ctx context.Context, sess acp.Session) error {
	opts, err := r.options()
	if err != nil {
		return err
	}

	fixed := r.protected && r.rt.Spec.ProtectedModeFixed
	if mode := r.rt.Spec.DefaultMode; opts.Mode == "" && r.start.Resume != nil && mode != "" && !fixed {
		if err := r.setMode(ctx, sess, mode); err != nil {
			r.log.Info("could not set the default mode", "mode", mode, "err", logErr(err))
		}
	}
	if opts.Mode != "" {
		if err := r.applyMode(ctx, sess, opts.Mode); err != nil {
			return err
		}
	}

	return r.applyModel(ctx, sess.ConfigOptions, opts)
}

func (r *runner) applyMode(ctx context.Context, sess acp.Session, mode string) error {
	spec := r.rt.Spec
	protectedMode := slices.Contains(spec.ProtectedModes, mode)

	var err error
	switch {
	case protectedMode && !r.protected:
		err = errors.New("the run is not protected")
	case protectedMode && spec.PolicyRefuses != nil && spec.PolicyRefuses(ctx, mode):
		err = errors.New("the managed policy disables it")
	default:
		err = r.setMode(ctx, sess, mode)
	}
	if err == nil {
		return nil
	}
	if !protectedMode || spec.DefaultMode == "" {
		return r.settingFail(ctx, textMode, mode, err)
	}

	r.log.Info("the mode is refused, the run asks before each step", "mode", mode, "err", logErr(err))
	if err := r.setMode(ctx, sess, spec.DefaultMode); err != nil {
		return r.settingFail(ctx, textMode, spec.DefaultMode, err)
	}
	r.events.status(fmt.Sprintf(statusAsks, r.start.Agent.Name, r.computer))
	return nil
}

func (r *runner) applyModel(ctx context.Context, options []acp.ConfigOption, opts runtimes.Options) error {
	var err error
	switch {
	case opts.Model != "" && configOption(options, acp.CategoryModel, opts.Model) == nil:
		return failf(textModel, r.rt.Spec.Name, opts.Model, "it is not offered")
	case opts.Model != "":
		if options, err = r.setOption(ctx, options, acp.CategoryModel, opts.Model); err != nil {
			return r.settingFail(ctx, textModel, opts.Model, err)
		}
	// the adapter re-sends the person's settings.model on resume, and default would replace it
	case r.resumed && r.rt.Prefs.Model == "":
		options = r.setNoChoice(ctx, options, acp.CategoryModel)
	}

	switch {
	case opts.Effort != "" && configOption(options, acp.CategoryThoughtLevel, opts.Effort) == nil:
		return failf(textEffort, r.rt.Spec.Name, opts.Effort, "it is not offered")
	case opts.Effort != "":
		if options, err = r.setOption(ctx, options, acp.CategoryThoughtLevel, opts.Effort); err != nil {
			return r.settingFail(ctx, textEffort, opts.Effort, err)
		}
	case r.resumed:
		options = r.setNoChoice(ctx, options, acp.CategoryThoughtLevel)
	}

	if line := modelStatus(options); line != "" {
		r.events.status(line)
	}
	return nil
}

func (r *runner) setOption(ctx context.Context, options []acp.ConfigOption, category, value string) ([]acp.ConfigOption, error) {
	i := slices.IndexFunc(options, func(o acp.ConfigOption) bool { return o.Category == category })
	if i < 0 {
		return options, errors.New("it is not offered")
	}

	got, err := r.conn.SetConfigOption(ctx, r.sessionID, options[i].ID, value)
	switch {
	case err != nil:
		return options, err
	case len(got) == 0:
		return options, nil
	}
	return got, nil
}

// a resumed session would otherwise keep the transcript's model, so Default must be sent explicitly
func (r *runner) setNoChoice(ctx context.Context, options []acp.ConfigOption, category string) []acp.ConfigOption {
	if configOption(options, category, noChoice) == nil {
		return options
	}
	got, err := r.setOption(ctx, options, category, noChoice)
	if err != nil {
		r.log.Info("could not set the default", "option", category, "err", logErr(err))
	}
	return got
}

func modelStatus(options []acp.ConfigOption) string {
	model, ok := currentName(options, acp.CategoryModel)
	if !ok {
		return ""
	}
	line := fmt.Sprintf(statusModel, model)
	if effort, ok := currentName(options, acp.CategoryThoughtLevel); ok {
		line += fmt.Sprintf(statusEffort, effort)
	}
	return line
}

func currentName(options []acp.ConfigOption, category string) (string, bool) {
	for _, o := range options {
		if o.Category != category {
			continue
		}
		for _, v := range o.Options {
			switch {
			case v.Value != o.CurrentValue:
			case v.Value == noChoice && v.Description != "":
				return v.Description, true
			default:
				return cmp.Or(v.Name, v.Value), true
			}
		}
		return o.CurrentValue, o.CurrentValue != ""
	}
	return "", false
}

func (r *runner) setMode(ctx context.Context, sess acp.Session, mode string) error {
	conn, session := r.agent()
	switch o := configOption(sess.ConfigOptions, acp.CategoryMode, mode); {
	case o != nil:
		_, err := conn.SetConfigOption(ctx, session, o.ID, mode)
		return err
	case sess.Modes != nil && slices.ContainsFunc(sess.Modes.AvailableModes, func(m acp.Mode) bool { return m.ID == mode }):
		return conn.SetMode(ctx, session, mode)
	default:
		return errors.New("it is not offered")
	}
}

func configOption(opts []acp.ConfigOption, category, value string) *acp.ConfigOption {
	for i, o := range opts {
		if o.Category == category && slices.ContainsFunc(o.Options, func(v acp.ConfigValue) bool { return v.Value == value }) {
			return &opts[i]
		}
	}
	return nil
}

func (r *runner) settingFail(ctx context.Context, format, value string, err error) error {
	var rpcErr *acp.RPCError
	switch {
	case errors.As(err, &rpcErr):
		text := fmt.Sprintf(format, r.rt.Spec.Name, value, rpcErr.Text())
		return agentFail(text, fmt.Sprintf(format, r.rt.Spec.Name, value, logErr(err)))
	case errors.Is(err, acp.ErrClosed), ctx.Err() != nil, r.agentCtx.Err() != nil, r.stopping.Load():
		return r.agentFailure(ctx, err)
	}
	return failf(format, r.rt.Spec.Name, value, err.Error())
}

func (r *runner) applyAskMode(ctx context.Context, sess acp.Session) error {
	spec := r.rt.Spec
	if spec.AskMode == "" {
		return nil
	}

	err := r.setMode(ctx, sess, spec.AskMode)
	if err == nil {
		return nil
	}
	if spec.DefaultMode == "" {
		return r.settingFail(ctx, textMode, spec.AskMode, err)
	}

	r.log.Info("could not switch to the ask mode, using the default mode", "mode", spec.AskMode, "err", logErr(err))
	if err := r.setMode(ctx, sess, spec.DefaultMode); err != nil {
		return r.settingFail(ctx, textMode, spec.DefaultMode, err)
	}
	return nil
}
