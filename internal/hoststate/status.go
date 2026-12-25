package hoststate

import (
	"path/filepath"
	"time"
)

const (
	StateRunning      = "running"
	StateNotConnected = "not_connected"
	StateConnectAgain = "connect_again"
	StateReplaced     = "replaced"
)

type Status struct {
	PID              int         `json:"pid"`
	Version          string      `json:"version,omitempty"`
	StartedAt        time.Time   `json:"startedAt"`
	HeartbeatAt      time.Time   `json:"heartbeatAt"`
	Server           string      `json:"server"`
	Host             *StatusHost `json:"host,omitempty"`
	ReportedRevision int         `json:"reportedRevision"`
	LastSyncAt       *time.Time  `json:"lastSyncAt,omitempty"`
	LastError        string      `json:"lastError,omitempty"`
	State            string      `json:"state"`
	MaxRuns          int         `json:"maxRuns"`
	KeepAwake        bool        `json:"keepAwake"`
	Protection       *Evaluation `json:"protection,omitempty"`
	UpdateRequired   *Update     `json:"updateRequired,omitempty"`
	Runs             []StatusRun `json:"runs"`
}

type Update struct {
	Version    string `json:"version"`
	Minimum    string `json:"minimum"`
	Generation string `json:"generation,omitempty"`
}

type StatusHost struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type StatusRun struct {
	Run       string    `json:"run"`
	Task      string    `json:"task"`
	Folder    string    `json:"folder"`
	Runtime   string    `json:"runtime"`
	State     string    `json:"state"`
	StartedAt time.Time `json:"startedAt"`
}

const (
	ProtectionOn          = "on"
	ProtectionOff         = "off"
	ProtectionUnavailable = "unavailable"
)

type Evaluation struct {
	State     string              `json:"state"`
	Mechanism string              `json:"mechanism"`
	Reason    string              `json:"reason,omitempty"`
	Network   string              `json:"network"`
	Read      []string            `json:"read"`
	Runtimes  []RuntimeProtection `json:"runtimes"`
}

type RuntimeProtection struct {
	ID        string `json:"id"`
	Protected bool   `json:"protected"`
	Key       string `json:"key,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func (d *Dir) statusPath() string {
	return filepath.Join(d.root, "status.json")
}

func (d *Dir) LoadStatus() (Status, error) {
	var s Status
	if err := readJSON(d.statusPath(), &s); err != nil {
		return Status{}, err
	}
	return s, nil
}

func (d *Dir) SaveStatus(s Status) error {
	return writeJSON(d.statusPath(), s)
}
