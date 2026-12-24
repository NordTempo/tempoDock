package node

// NetworkJoin is another environment's network a container is in, and the
// names it is reached by there.
type NetworkJoin struct {
	Network string
	Aliases []string
}
