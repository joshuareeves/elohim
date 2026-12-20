// Package agents is the hub's side of the hub ↔ agent connection
// (ARCHITECTURE.md §7, spec m1/agent-enrollment): the dialer that connects
// to every registered machine's agent, the check of what the agent presents,
// the version handshake that comes before any other call (spec
// m1/agent-update), enrollment, which turns a one-time token into the
// machine's certificate, and renewal, which replaces that certificate, with a new key, before or
// after it expires. It also takes in the metrics that agents stream
// (spec m1/metrics-store) and hands them to the store, and has agents update
// themselves and records how that ends (spec m1/agent-update).
//
// Everything an agent sends is untrusted. A token, a certificate signing
// request, a certificate, a version, the state of an update and a batch of
// metric samples are checked
// here and nowhere else, and no text from an agent reaches a log message or
// an audit entry, with one exception: the checked version of an incompatible
// agent, as a field of its own.
package agents
