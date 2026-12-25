package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/acp"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/runtimes"
)

func models(current string) acp.ConfigOption {
	return acp.ConfigOption{ID: "model", Category: acp.CategoryModel, CurrentValue: current, Options: []acp.ConfigValue{
		{Value: noChoice, Name: "Default", Description: "Sonnet 5.5"},
		{Value: "opus", Name: "Opus"},
		{Value: "haiku"},
	}}
}

func efforts(current string) acp.ConfigOption {
	return acp.ConfigOption{ID: "effort", Category: acp.CategoryThoughtLevel, CurrentValue: current, Options: []acp.ConfigValue{
		{Value: "low", Name: "Low"},
		{Value: "high", Name: "High"},
	}}
}

func TestCurrentName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		options []acp.ConfigOption
		want    string
		ok      bool
	}{
		{name: "named value", options: []acp.ConfigOption{models("opus")}, want: "Opus", ok: true},
		{name: "unnamed value shows the value", options: []acp.ConfigOption{models("haiku")}, want: "haiku", ok: true},
		{name: "default shows what it stands for", options: []acp.ConfigOption{models(noChoice)}, want: "Sonnet 5.5", ok: true},
		{name: "value not offered shows the raw value", options: []acp.ConfigOption{models("gone")}, want: "gone", ok: true},
		{name: "no current value", options: []acp.ConfigOption{models("")}},
		{name: "other category only", options: []acp.ConfigOption{efforts("high")}},
		{name: "no options"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := currentName(tc.options, acp.CategoryModel)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.ok, ok)
		})
	}
}

func TestModelStatus(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		options []acp.ConfigOption
		want    string
	}{
		{name: "model and effort", options: []acp.ConfigOption{models("opus"), efforts("high")}, want: "Model: Opus, effort: High"},
		{name: "model only", options: []acp.ConfigOption{models("opus")}, want: "Model: Opus"},
		{name: "effort without a model says nothing", options: []acp.ConfigOption{efforts("high")}},
		{name: "nothing offered"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, modelStatus(tc.options))
		})
	}
}

func TestConfigOption(t *testing.T) {
	t.Parallel()

	options := []acp.ConfigOption{efforts("low"), models("opus")}

	tests := []struct {
		name     string
		category string
		value    string
		want     string
	}{
		{name: "offered value", category: acp.CategoryModel, value: "haiku", want: "model"},
		{name: "value of another category", category: acp.CategoryModel, value: "high"},
		{name: "value not offered", category: acp.CategoryThoughtLevel, value: "max"},
		{name: "category not offered", category: acp.CategoryMode, value: noChoice},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := configOption(options, tc.category, tc.value)
			if tc.want == "" {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.Equal(t, tc.want, got.ID)
			assert.Same(t, &options[1], got)
		})
	}
}

func TestRunner_settingFail(t *testing.T) {
	t.Parallel()

	exited := make(chan struct{})
	close(exited)
	internal := &acp.RPCError{Code: -32603, Message: "Internal error", Data: json.RawMessage(`{"message":"the model is retired"}`)}

	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "an agent's error shows its own words", err: internal,
			want: "Fake agent could not switch to the model old: the model is retired."},
		{name: "an agent that exited mid-setting", err: fmt.Errorf("session/set_config_option: %w", acp.ErrClosed),
			want: "Fake agent stopped unexpectedly (exit code 3). See `desklet host logs --run run_1`."},
		{name: "a setting the host refuses keeps its reason", err: errors.New("it is not offered"),
			want: "Fake agent could not switch to the model old: it is not offered."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &runner{rt: runtimes.Detected{Spec: runtimes.Spec{Name: "Fake agent"}}, exited: exited, exitCode: 3,
				start: hostapi.Start{Run: "run_1"}, agentCtx: t.Context()}
			err := r.settingFail(t.Context(), textModel, "old", tt.err)
			require.Error(t, err)
			assert.Equal(t, tt.want, err.Error())
		})
	}
}
