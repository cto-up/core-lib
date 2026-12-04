package db

import "time"

// LastSeenTrackedSince is when core_users.last_seen_at started being stamped
// (migration 20260822174405). An account never stamped has been quiet at most
// since then, whatever its created_at says.
var LastSeenTrackedSince = time.Date(2026, 8, 22, 0, 0, 0, 0, time.UTC)
