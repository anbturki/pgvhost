package router

import "time"

// CancelResult is what became of a cancel request.
type CancelResult string

const (
	CancelForwarded CancelResult = "forwarded"
	CancelUnknown   CancelResult = "unknown"
	CancelFailed    CancelResult = "failed"
)

// Observer counts what the router does, for its metrics.
type Observer interface {
	Accepted()
	TurnedAway()
	SessionOpened(route string)
	SessionClosed(route string)
	Refused(sqlState string)
	Cancelled(result CancelResult)
	UpstreamConnected(route string, took time.Duration)
}
