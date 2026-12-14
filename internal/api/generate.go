package api

// api/openapi.json is the API's description, for clients and the web UI's
// typed client (ui: pnpm gen:api).
//go:generate sh -c "cd ../.. && go run ./cmd/wisp openapi > api/openapi.json.tmp && mv api/openapi.json.tmp api/openapi.json"
