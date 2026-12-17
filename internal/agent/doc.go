// Package agent is the Elohim agent: the process on each managed machine
// that the hub dials (ARCHITECTURE.md §7, spec m1/agent-enrollment). It
// holds the agent's two commands, enroll and run, the state folder they
// share, and the listener that completes a TLS handshake only with the
// pinned hub key.
package agent
