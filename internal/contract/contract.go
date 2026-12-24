// Package contract holds the JSON shapes the collector returns, as defined in
// contracts/ and docs/02-kontrak-data.md. Pointer fields encode as null when a
// value could not be read.
package contract

// Snapshot is the response of the snapshot query (contracts/snapshot.json).
type Snapshot struct {
	V         int       `json:"v"`
	Collector string    `json:"collector"`
	SampledAt int64     `json:"sampledAt"`
	Host      Host      `json:"host"`
	Resources Resources `json:"resources"`
	Services  []Service `json:"services"`
	Security  Security  `json:"security"`
	Apps      []App     `json:"apps"`
}

// Host describes the machine.
type Host struct {
	Name      *string `json:"name"`
	OS        *string `json:"os"`
	Arch      string  `json:"arch"`
	UptimeSec *int64  `json:"uptimeSec"`
}

// Resources are the sampled usage values. Percentages are 0-100, sizes are
// bytes and network rates are bytes per second.
type Resources struct {
	CPU       *float64    `json:"cpu"`
	IOWait    *float64    `json:"iowait"`
	Steal     *float64    `json:"steal"`
	RAM       *float64    `json:"ram"`
	RAMTotal  *uint64     `json:"ramTotal"`
	RAMUsed   *uint64     `json:"ramUsed"`
	Swap      *float64    `json:"swap"`
	Disk      *float64    `json:"disk"`
	DiskTotal *uint64     `json:"diskTotal"`
	DiskUsed  *uint64     `json:"diskUsed"`
	Inode     *float64    `json:"inode"`
	NetRx     *float64    `json:"netRx"`
	NetTx     *float64    `json:"netTx"`
	Load      *[3]float64 `json:"load"`
}

// Service is the state of one systemd unit from the collector config.
type Service struct {
	Name   string `json:"name"`
	Active *bool  `json:"active"`
}

// Security summarises SSH logins. Empty until the log readers exist.
type Security struct {
	FailedLogins24h *int       `json:"failedLogins24h"`
	TopFailedIP     *string    `json:"topFailedIp"`
	LastLogin       *LastLogin `json:"lastLogin"`
}

// LastLogin is the most recent successful SSH login.
type LastLogin struct {
	At   int64  `json:"at"`
	User string `json:"user"`
	IP   string `json:"ip"`
}

// App is a web application registered with the collector.
type App struct {
	Name            string `json:"name"`
	Type            string `json:"type"`
	QueueSeenAt     *int64 `json:"queueSeenAt"`
	SchedulerSeenAt *int64 `json:"schedulerSeenAt"`
	Errors24h       *int   `json:"errors24h"`
}

// History is the response of the history query (contracts/history.json).
type History struct {
	V       int     `json:"v"`
	Metric  string  `json:"metric"`
	Range   string  `json:"range"`
	Unit    string  `json:"unit"`
	StepSec int64   `json:"stepSec"`
	Points  []Point `json:"points"`
}

// Point is one chart bucket starting at T.
type Point struct {
	T   int64   `json:"t"`
	Avg float64 `json:"avg"`
	Max float64 `json:"max"`
}

// Errors is the response of the errors query (contracts/errors.json).
type Errors struct {
	V      int          `json:"v"`
	App    string       `json:"app"`
	Since  int64        `json:"since"`
	Groups []ErrorGroup `json:"groups"`
}

// ErrorGroup is a set of log errors sharing a fingerprint.
type ErrorGroup struct {
	Fingerprint string `json:"fingerprint"`
	Type        string `json:"type"`
	Message     string `json:"message"`
	Location    string `json:"location"`
	Count       int    `json:"count"`
	FirstAt     int64  `json:"firstAt"`
	LastAt      int64  `json:"lastAt"`
}

// ErrorResponse is written to stdout when a query fails.
type ErrorResponse struct {
	V     int         `json:"v"`
	Error ErrorDetail `json:"error"`
}

// ErrorDetail carries a machine code and an Indonesian message for the app.
type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error codes from docs/02-kontrak-data.md.
const (
	CodeUnknownCommand  = "unknown_command"
	CodeInvalidArgument = "invalid_argument"
	CodeNotFound        = "not_found"
	CodeUnavailable     = "unavailable"
)

// Heartbeat is the summary a collector posts to each watcher every sample
// (contracts/heartbeat.json).
type Heartbeat struct {
	V         int                `json:"v"`
	Collector string             `json:"collector"`
	SampledAt int64              `json:"sampledAt"`
	Resources HeartbeatResources `json:"resources"`
	Services  []Service          `json:"services"`
	Apps      []HeartbeatApp     `json:"apps"`
}

// HeartbeatResources are the values the watcher judges rules on.
type HeartbeatResources struct {
	CPU  *float64    `json:"cpu"`
	RAM  *float64    `json:"ram"`
	Swap *float64    `json:"swap"`
	Disk *float64    `json:"disk"`
	Load *[3]float64 `json:"load"`
}

// HeartbeatApp carries the Laravel queue and scheduler signs of one app.
type HeartbeatApp struct {
	Name            string `json:"name"`
	QueueSeenAt     *int64 `json:"queueSeenAt"`
	SchedulerSeenAt *int64 `json:"schedulerSeenAt"`
}

// HeartbeatFrom summarises a snapshot.
func HeartbeatFrom(s Snapshot) Heartbeat {
	hb := Heartbeat{
		V:         s.V,
		Collector: s.Collector,
		SampledAt: s.SampledAt,
		Resources: HeartbeatResources{
			CPU:  s.Resources.CPU,
			RAM:  s.Resources.RAM,
			Swap: s.Resources.Swap,
			Disk: s.Resources.Disk,
			Load: s.Resources.Load,
		},
		Services: s.Services,
		Apps:     make([]HeartbeatApp, 0, len(s.Apps)),
	}
	if hb.Services == nil {
		hb.Services = []Service{}
	}
	for _, a := range s.Apps {
		hb.Apps = append(hb.Apps, HeartbeatApp{Name: a.Name, QueueSeenAt: a.QueueSeenAt, SchedulerSeenAt: a.SchedulerSeenAt})
	}
	return hb
}
