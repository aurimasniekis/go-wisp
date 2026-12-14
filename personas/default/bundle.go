// Package defaultpersona embeds the default persona bundle, so the binary has
// a persona without the repository.
package defaultpersona

import _ "embed"

// YAML is the bundle's persona.yaml.
//
//go:embed persona.yaml
var YAML []byte
