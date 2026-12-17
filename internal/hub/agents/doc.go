// Package agents is the hub's side of the hub ↔ agent connection
// (ARCHITECTURE.md §7, spec m1/agent-enrollment): the dialer that connects
// to every registered machine's agent, the check of what the agent presents,
// and enrollment, which turns a one-time token into the machine's
// certificate.
//
// Everything an agent sends is untrusted. A token, a certificate signing
// request and a certificate are checked here and nowhere else, and no text
// from an agent reaches a log message or an audit entry.
package agents
