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
	Traffic   *Traffic  `json:"traffic"`
	Packages  *Packages `json:"packages"`
	Apps      []App     `json:"apps"`

	// HeartbeatTraffic is sent to watchers but not stored in the snapshot.
	HeartbeatTraffic *HeartbeatTraffic `json:"-"`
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

// Security summarises SSH logins from journald. Nil fields mean the journal
// could not be read.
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

// Traffic summarises the nginx access logs over the last hour.
type Traffic struct {
	Requests1h int64         `json:"requests1h"`
	Status     TrafficStatus `json:"status"`
	TopIPs     []IPCount     `json:"topIps"`
	TopPaths   []PathCount   `json:"topPaths"`
}

// TrafficStatus counts responses per status class.
type TrafficStatus struct {
	S2xx int64 `json:"2xx"`
	S3xx int64 `json:"3xx"`
	S4xx int64 `json:"4xx"`
	S5xx int64 `json:"5xx"`
}

// IPCount is one client address and its number of requests.
type IPCount struct {
	IP    string `json:"ip"`
	Count int64  `json:"count"`
}

// PathCount is one request path, without query string, and its number of
// requests.
type PathCount struct {
	Path  string `json:"path"`
	Count int64  `json:"count"`
}

// Packages reports pending package updates. Nil means the distribution has no
// apt-get or no check has worked yet.
type Packages struct {
	Manager   string `json:"manager"`
	CheckedAt int64  `json:"checkedAt"`
	// ListsUpdatedAt is when the package lists last changed; nil when there
	// are none, so zero updates says nothing.
	ListsUpdatedAt *int64   `json:"listsUpdatedAt"`
	Upgradable     int      `json:"upgradable"`
	Security       int      `json:"security"`
	SecurityNames  []string `json:"securityNames"`
	RebootRequired bool     `json:"rebootRequired"`
	RebootPackages []string `json:"rebootPackages"`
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
	Traffic   *HeartbeatTraffic  `json:"traffic"`
	Packages  *HeartbeatPackages `json:"packages"`
	Apps      []HeartbeatApp     `json:"apps"`
}

// HeartbeatTraffic carries what the watcher needs for the 5xx and traffic
// spike rules.
type HeartbeatTraffic struct {
	Requests5m  int64 `json:"requests5m"`
	Errors5xx5m int64 `json:"errors5xx5m"`
	// BaselinePerMin is the average requests per minute in the same UTC hour
	// over the previous 7 days; nil until 7 days of data exist.
	BaselinePerMin *float64 `json:"baselinePerMin"`
}

// HeartbeatPackages is Packages without the names, to keep heartbeats small.
type HeartbeatPackages struct {
	CheckedAt      int64 `json:"checkedAt"`
	Upgradable     int   `json:"upgradable"`
	Security       int   `json:"security"`
	RebootRequired bool  `json:"rebootRequired"`
}

// Event is one entry of POST /v1/events (contracts/events.json).
type Event struct {
	ID   string         `json:"id"`
	Type string         `json:"type"`
	At   int64          `json:"at"`
	Data map[string]any `json:"data"`
}

// Events is the body of POST /v1/events.
type Events struct {
	V      int     `json:"v"`
	Events []Event `json:"events"`
}

// Event types from docs/02-kontrak-data.md.
const (
	EventSSHLogin       = "ssh_login"
	EventSSHFailedBurst = "ssh_failed_burst"
	EventOOMKill        = "oom_kill"
	EventAppErrorNew    = "app_error_new"
)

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
	hb.Traffic = s.HeartbeatTraffic
	if p := s.Packages; p != nil {
		hb.Packages = &HeartbeatPackages{CheckedAt: p.CheckedAt, Upgradable: p.Upgradable, Security: p.Security, RebootRequired: p.RebootRequired}
	}
	if hb.Services == nil {
		hb.Services = []Service{}
	}
	for _, a := range s.Apps {
		hb.Apps = append(hb.Apps, HeartbeatApp{Name: a.Name, QueueSeenAt: a.QueueSeenAt, SchedulerSeenAt: a.SchedulerSeenAt})
	}
	return hb
}
