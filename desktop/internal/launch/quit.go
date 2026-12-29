package launch

// Text of the question before the app stops its relay.
const (
	QuitTitle   = "Quit Knoll and stop the relay?"
	QuitMessage = "All nodes and people of this relay lose their connection until Knoll runs again. The dens keep running."
)

// Quit is what the app knows when something asks it to quit.
type Quit struct {
	RelayHere   bool // the server in this app runs a relay. An app that is attached to another server has none
	Decided     bool // the app quits already: a signal, an update, the self-check, or the answer to the question
	SessionEnds bool // a logout, restart or shutdown of the machine: a question would stop it
	Hidden      bool // a hidden test run shows no dialog
}

// Ask reports whether the app asks the user before it quits.
func (q Quit) Ask() bool { return q.RelayHere && !q.Decided && !q.SessionEnds && !q.Hidden }
