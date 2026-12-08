// Package api holds openapi.yaml, the specification of karukan's HTTP API,
// for the code that reads it at run time: internal/mcp takes the schemas of
// its write tools' arguments and results from it.
package api

import _ "embed"

// OpenAPI is openapi.yaml, as it was when karukan was built.
//
//go:embed openapi.yaml
var OpenAPI []byte
