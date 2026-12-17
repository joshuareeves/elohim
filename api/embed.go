// Package api embeds the JSON Schemas of the hub's public contracts, so the
// hub validates with the same files the UI's TypeScript types are generated
// from (task generate). The OpenAPI contract (openapi.yaml) is compiled into
// the hub as generated code instead; these two schemas describe what OpenAPI
// 3.0 can't express well.
package api

import (
	"bytes"
	_ "embed"
)

//go:embed screen.schema.json
var screenSchema []byte

//go:embed live.schema.json
var liveSchema []byte

// ScreenSchema returns screen.schema.json, the format of screen declarations,
// core and module alike, as a copy the caller may keep. It's a JSON Schema
// 2020-12 document; internal/hub/screens compiles it and checks bindings on
// top.
func ScreenSchema() []byte {
	return bytes.Clone(screenSchema)
}

// LiveSchema returns live.schema.json, the messages of the live channel at
// /api/v1/live, as a copy the caller may keep. internal/hub/live validates
// what clients send against its ClientMessage definition.
func LiveSchema() []byte {
	return bytes.Clone(liveSchema)
}
