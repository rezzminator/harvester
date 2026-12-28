// Package daemon owns the persistent harvester and its stdio proxy.
//
//   - lifecycle.go: probe, start, stop and ensure the daemon
//   - server.go: the daemon itself, its admission, drain and gateway
//   - endpoint.go: the daemon ends once no client can reach it
//   - replace.go: hand the endpoint to another build
//   - proxy.go: the stdio proxy
//   - proxy_requests.go: the proxy's concurrent requests and cancellations
//   - proxy_recovery.go: the proxy's daemon errors and session replay
//   - search.go: the managed search backend beside the daemon
package daemon
