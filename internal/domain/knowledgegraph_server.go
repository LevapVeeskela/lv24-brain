package domain

// Node and edge kinds that only the server's graph route emits (S4 §10): an
// admin scope (another user, or the whole organisation) adds the users and
// enrolled machines behind the sessions. The local export never has them.
const (
	GraphNodeUser    = "user"
	GraphNodeMachine = "machine"
	// GraphEdgeOwns joins a user to a session it owns.
	GraphEdgeOwns = "owns"
	// GraphEdgeRan joins an enrolled machine to a session it ran.
	GraphEdgeRan = "ran"
	// GraphUserIDPrefix and GraphMachineIDPrefix prefix the node ids.
	GraphUserIDPrefix    = "user:"
	GraphMachineIDPrefix = "machine:"
)
