// Package moduleprotocol is the module protocol (ARCHITECTURE.md §8, spec
// m1/module-sdk): the gRPC service generated from
// api/proto/elohim/module/v1 (the *.pb.go files, written by task generate).
// It's internal to the SDK so the generated types stay out of its public
// surface: modules and the agent use it through elohim/sdk/plugin.
package moduleprotocol
