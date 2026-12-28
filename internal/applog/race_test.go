//go:build race

package applog

// raceEnabled says the tests run with the race detector, where some are
// smaller to stay well under the time limit.
const raceEnabled = true
