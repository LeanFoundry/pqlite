package pgdt

import "time"

// Clock holds the two time stamps that functions and typed literals read, in microseconds since
// 2000-01-01 UTC like a timestamptz. Stmt is statement_timestamp: taken once when a protocol
// message arrives (SetCurrentStatementStartTimestamp, postgres.c:4763). Xact is
// transaction_timestamp, which copies Stmt when the transaction starts (StartTransaction,
// xact.c:2207). Used is set when an input function reads the clock for now, today, tomorrow or
// yesterday: the value depends on the time of the statement, so a plan that holds it must not be
// cached.
type Clock struct {
	Xact, Stmt int64
	Used       bool
}

// Now is GetCurrentTimestamp (timestamp.c:1645): the current time to the microsecond.
func Now() int64 {
	return time.Now().UnixMicro() - (PostgresEpochJDate-UnixEpochJDate)*UsecsPerDay
}
