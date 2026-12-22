package front

// Waiting is a message a gateway received and the assistants have not taken
// in, as after a restart: the gateway reads it again from where it came.
type Waiting struct {
	Message string // the gateway's message id, as Msg.ID
	Kind    string // what it was: the gateway's word
	User    int64  // who wrote it: the gateway's id for them
	// Stale says it is too old, or was tried too often, to be taken in: the
	// gateway asks for it again instead. Expired says it is too old even for
	// that.
	Stale, Expired bool
	// Attachment is the file of it that is already kept, if one is.
	Attachment string
}
