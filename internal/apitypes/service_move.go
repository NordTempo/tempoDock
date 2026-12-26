package apitypes

import "time"

// MoveServicesRequest moves services to an environment of another project,
// on the same server and of the same kind.
type MoveServicesRequest struct {
	Services    []ServiceToMove `json:"services" minItems:"1" maxItems:"100"`
	Project     string          `json:"project" minLength:"1" doc:"The project they go to" example:"club"`
	Environment string          `json:"environment" minLength:"1" doc:"Its environment" example:"production"`
	// Break are the uses between a service that moves and one that stays
	// that may break, of those a dry run lists as breaks. The move is
	// refused while there is another one.
	Break []ServiceUse `json:"break,omitempty" maxItems:"1000"`
	// DryRun only reports what the move would do.
	DryRun bool `json:"dry_run,omitempty"`
}

// ServiceUse is a service that uses another one.
type ServiceUse struct {
	Service string `json:"service" minLength:"1" example:"worker"`
	Uses    string `json:"uses" minLength:"1" example:"db"`
}

// ServiceToMove names a service and what it is called where it goes.
type ServiceToMove struct {
	Service string `json:"service" minLength:"1" example:"db"`
	// Name is its new name; empty keeps the one it has.
	Name string `json:"name,omitempty" example:"tickets-db"`
}

// MoveServicesResult is what a move of services does, or would do with
// dry_run.
type MoveServicesResult struct {
	Services []ServiceMoveEffect `json:"services"`
	// Breaks are the uses between a service that moves and one that stays:
	// neither reaches the other after the move.
	Breaks []ServiceMoveBreak `json:"breaks"`
	// Blocks are what has to be settled before the move can start.
	Blocks []ServiceMoveBlock `json:"blocks"`
	// Copies are the shared variables of the project they leave, which each
	// gets as its own, so its values stay the same.
	Copies []string `json:"copies"`
	// Gains are the shared variables of the project they go to that they get
	// on top.
	Gains []string `json:"gains"`
	// ByHand are the variables, as service.KEY, with the old address of a
	// renamed service typed in. It answers to that name too while they do.
	ByHand []string `json:"by_hand"`
	// Paths are the paths of domains (host/path) that go between a service
	// that moves and one that stays. They keep working, and hold both
	// environments on this server.
	Paths []string `json:"paths"`
	// ComposeFile is the file the environment they leave follows
	// (repo/path). While it has them, its next sync makes them again.
	ComposeFile string `json:"compose_file,omitempty"`
	// LoseSight are the people and groups, and Tokens the tokens, that see
	// them only through the project they leave.
	LoseSight []string `json:"lose_sight"`
	Tokens    []string `json:"tokens"`
	// Previews is how many open previews close. The next push opens them
	// again in the project they go to.
	Previews int `json:"previews"`
	// Move is the move that started; absent for a dry run.
	Move *ServiceMove `json:"move,omitempty"`
}

// How a service moves: a stateful one stops and starts on its volume, those
// that use one wait along with their requests held, others start beside the
// old container, and one that doesn't run only changes hands.
type ServiceMoveHow string

const (
	MovesStopped ServiceMoveHow = "stops"
	MovesWaiting ServiceMoveHow = "waits"
	MovesBeside  ServiceMoveHow = "beside"
	MovesIdle    ServiceMoveHow = "idle"
)

// ServiceMoveEffect is one service of a move, and how it moves.
type ServiceMoveEffect struct {
	Service string         `json:"service"`
	Name    string         `json:"name"`
	How     ServiceMoveHow `json:"how" enum:"stops,waits,beside,idle"`
}

// ServiceMoveBreak is a service that uses another one, of which only one
// moves. Service is "shared" for a shared variable.
type ServiceMoveBreak struct {
	Service   string   `json:"service"`
	Uses      string   `json:"uses"`
	Variables []string `json:"variables"`
	// Along is the one to take along to keep it working, empty when none
	// would.
	Along string `json:"along,omitempty"`
	// Namesake says the environment they go to has a service of the name
	// used, which it would reach instead.
	Namesake bool `json:"namesake,omitempty"`
}

// ServiceMoveBlock is what a service waits for before it can move.
type ServiceMoveBlock struct {
	Service string `json:"service"`
	Message string `json:"message"`
}

// ServiceMove is a move of services to another project's environment,
// running or the latest one. A move that fails puts everything back.
type ServiceMove struct {
	ID            int64      `json:"id"`
	Project       string     `json:"project"`
	Environment   string     `json:"environment"`
	ToProject     string     `json:"to_project"`
	ToEnvironment string     `json:"to_environment"`
	Status        MoveStatus `json:"status" enum:"running,rolling_back,succeeded,failed"`
	// Step is prepare (those that need no stop start beside the old ones),
	// stop (requests wait, and the others stop), start, switch (they belong
	// to the other project, all at once), cleanup (the old containers go) or
	// done.
	Step     MoveStep       `json:"step" enum:"prepare,sync,stop,copy,start,switch,cleanup,done"`
	Services []MovedService `json:"services"`
	// HeldFrom and HeldTo bound how long requests waited; absent when
	// nothing had to stop.
	HeldFrom *time.Time `json:"held_from,omitempty"`
	HeldTo   *time.Time `json:"held_to,omitempty"`
	// Error is why it failed, or why Dock tries the cleanup again.
	Error      string     `json:"error,omitempty"`
	CreatedBy  string     `json:"created_by"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// MovedService is one service of a ServiceMove and how far it got.
type MovedService struct {
	ServiceMoveEffect

	Status string `json:"status" enum:"waiting,syncing,synced,stopped,copied,started,healthy,failed"`
	Error  string `json:"error,omitempty"`
}
