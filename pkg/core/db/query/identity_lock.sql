-- name: LockIdentity :exec
-- One change at a time per sign-in account, across servers, until the commit.
SELECT pg_advisory_xact_lock(hashtextextended(@user_id::text, 1434));
