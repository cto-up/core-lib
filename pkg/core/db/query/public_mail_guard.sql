-- name: UseHumanCheck :execrows
-- 0 rows: this proof was used before.
INSERT INTO core_human_checks_used (id, expires_at) VALUES (@id, @expires_at)
ON CONFLICT (id) DO NOTHING;

-- name: PurgeHumanChecksUsed :exec
DELETE FROM core_human_checks_used WHERE expires_at < now();

-- name: LockPublicMailNetwork :exec
-- Serialises the sign-ups of one network across replicas until the commit.
SELECT pg_advisory_xact_lock(hashtextextended(encode(@network_hash::bytea, 'hex'), 503));

-- name: PurgePublicMailNetworks :exec
DELETE FROM core_public_mail_networks
WHERE first_at <= clock_timestamp() - make_interval(secs => @window_seconds::int);

-- name: ListPublicMailNetwork :many
SELECT email_hash, first_at FROM core_public_mail_networks
WHERE network_hash = @network_hash
  AND first_at > clock_timestamp() - make_interval(secs => @window_seconds::int)
ORDER BY first_at;

-- name: AddPublicMailNetwork :exec
INSERT INTO core_public_mail_networks (network_hash, email_hash) VALUES (@network_hash, @email_hash)
ON CONFLICT (network_hash, email_hash) DO UPDATE SET first_at = clock_timestamp();
