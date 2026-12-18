// Package agent is the Elohim agent: the process on each managed machine
// that the hub dials (ARCHITECTURE.md §7, spec m1/agent-enrollment). It
// holds the agent's two commands, enroll and run, the state folder they
// share, the listener that completes a TLS handshake only with the pinned
// hub key, and the buffer that metric samples wait in until the hub has
// acknowledged them (spec m1/metrics-collection).
package agent
