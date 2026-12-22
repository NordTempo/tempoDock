package apitypes

// ServiceLink says a service's live variables point at another service of
// its environment: Variables names them, never their values.
type ServiceLink struct {
	From      string   `json:"from,omitempty" doc:"The service that has the variables; left out when they are shared, which a service gets unless it sets its own"`
	To        string   `json:"to"`
	Variables []string `json:"variables"`
}
