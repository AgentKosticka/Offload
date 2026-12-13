package docker

import _ "embed"

//go:embed compose.yaml
var Compose string

//go:embed Dockerfile
var Dockerfile string
