package acp

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigOption_UnmarshalJSON(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want []ConfigValue
	}{
		{
			name: "flat",
			raw:  `{"id":"mode","category":"mode","options":[{"value":"default","name":"Default"},{"value":"plan","name":"Plan"}]}`,
			want: []ConfigValue{{Value: "default", Name: "Default"}, {Value: "plan", Name: "Plan"}},
		},
		{
			name: "grouped",
			raw: `{"id":"model","category":"model","options":[{"group":"a","name":"A","options":[{"value":"m1","name":"M1"}]},` +
				`{"group":"b","name":"B","options":[{"value":"m2","name":"M2"}]}]}`,
			want: []ConfigValue{{Value: "m1", Name: "M1"}, {Value: "m2", Name: "M2"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var o ConfigOption
			require.NoError(t, json.Unmarshal([]byte(tt.raw), &o))
			assert.Equal(t, tt.want, o.Options)
			assert.NotEmpty(t, o.Category)
		})
	}
}

func TestRPCError_Text(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{name: "a turn error keeps its text in data.message",
			data: `{"message":"Quota exceeded. Check your plan and billing details.","codexErrorInfo":"usageLimitExceeded"}`,
			want: "Quota exceeded. Check your plan and billing details."},
		{name: "a thrown error keeps its text in data.details", data: `{"details":"spawn codex ENOENT"}`,
			want: "spawn codex ENOENT"},
		{name: "no data", want: "Internal error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := &RPCError{Code: CodeInternalError, Message: "Internal error", Data: json.RawMessage(tt.data)}
			assert.Equal(t, tt.want, e.Text())
		})
	}
}
