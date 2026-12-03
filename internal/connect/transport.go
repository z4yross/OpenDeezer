package connect

// Transport carries sealed frames between the members of one room. It is the
// seam the relay will plug into: a transport knows the room id and device ids
// (both are in the clear header of every frame) and never a key.
//
// What a transport must do:
//
//   - deliver a frame to the member named by `to`, or to every member it can
//     reach when `to` is zero. Delivery is best effort; frames may be dropped,
//     duplicated or reordered, and the layer above copes;
//   - hand every frame that arrives to Hooks.Receive, whoever it claims to be
//     from. It authenticates nothing: Receive does, and reports the link's
//     real peer with Link.Trust;
//   - send Hooks.Greeting on every link it opens, so the other end learns who
//     is there without waiting for the next state.
type Transport interface {
	Start(h Hooks) error
	Send(to DeviceID, frame []byte) error
	Close() error
}

// Hooks is what a Transport calls back.
type Hooks struct {
	// Receive gets one frame. It is called from the transport's goroutines,
	// possibly several at once, and must not block for long.
	Receive func(frame []byte, link Link)
	// Greeting builds the first frame for a new link, or nil when there is
	// nothing to say.
	Greeting func() []byte
}

// Link is the path a frame arrived on.
type Link interface {
	// Trust tells the transport that a frame from this link authenticated as
	// coming from id. A transport sends a device's frames only over links
	// that were trusted for it (or that it opened to it itself), and drops a
	// link whose first frame was not.
	Trust(id DeviceID)
}

// Redialer is a Transport that can rebuild its link to one device at once,
// instead of waiting for the next beacon. A Node calls it when a device has
// gone quiet or a request to it is not answered: drop says the current link
// is to be closed first (it may be dead without either end knowing, as a TCP
// connection to a phone that was frozen in the background is), otherwise a
// link is only opened when there is none.
type Redialer interface {
	Redial(id DeviceID, drop bool)
}
