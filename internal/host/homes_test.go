package host

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
)

func TestHomeKey(t *testing.T) {
	t.Parallel()

	owner := hostapi.Author{Role: roleOwner, Name: "Ann"}
	guest := hostapi.Author{Role: "guest", Name: "Bob"}
	tests := []struct {
		name  string
		start hostapi.Start
		want  string
	}{
		{name: "owner task", start: hostapi.Start{Task: hostapi.Task{From: owner}}, want: hoststate.HomeOwner},
		{name: "guest task", start: hostapi.Start{Task: hostapi.Task{From: guest}}, want: hoststate.HomeShared},
		{name: "owner task with a guest follow-up",
			start: hostapi.Start{Task: hostapi.Task{From: owner}, FollowUp: &hostapi.FollowUp{From: guest}},
			want:  hoststate.HomeShared},
		{name: "owner task with a guest remark",
			start: hostapi.Start{Task: hostapi.Task{From: owner},
				Returned: &hostapi.Returned{Remarks: []hostapi.Remark{{From: owner}, {From: guest}}}},
			want: hoststate.HomeShared},
		{name: "owner follow-up with a guest's message remark",
			start: hostapi.Start{Task: hostapi.Task{From: owner},
				FollowUp: &hostapi.FollowUp{From: owner, Remarks: []hostapi.Remark{{From: guest}}}},
			want: hoststate.HomeShared},
		{name: "owner task with owner follow-up and remarks",
			start: hostapi.Start{Task: hostapi.Task{From: owner}, FollowUp: &hostapi.FollowUp{From: owner},
				Returned: &hostapi.Returned{Remarks: []hostapi.Remark{{From: owner}}}},
			want: hoststate.HomeOwner},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, homeClass(startAuthors(tc.start)))
		})
	}
}

func TestRunner_sameWay(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		recorded  string
		way       runtimes.Payment
		protected bool
		want      bool
	}{
		{name: "the same way resumes", recorded: "chatgpt", way: runtimes.PaymentChatGPT, protected: true, want: true},
		{name: "another way starts a new session", recorded: "chatgpt", way: runtimes.PaymentKey, protected: true},
		{name: "an older session paid with the key resumes on the key", way: runtimes.PaymentKey, protected: true,
			want: true},
		{name: "an older session does not resume on the plan", way: runtimes.PaymentChatGPT, protected: true},
		{name: "an unprotected run always resumes", recorded: "chatgpt", way: runtimes.PaymentKey, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, err := hoststate.Open(t.TempDir())
			require.NoError(t, err)
			key := hoststate.HomeKey{Runtime: "codex", Agent: "agt_a", Task: "tsk_1", Class: hoststate.HomeOwner}
			_, err = dir.TaskHome(key, "run_1", "boot1")
			require.NoError(t, err)
			require.NoError(t, dir.AddHomeSession(key, "s1", tt.recorded))

			r := &runner{opts: runOpts{Dir: dir}, protected: tt.protected, way: tt.way, taskHome: key,
				log: slog.New(slog.DiscardHandler)}
			assert.Equal(t, tt.want, r.sameWay("s1"))
		})
	}
}
