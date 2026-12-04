-- SSH host-key pinning for SFTP mounts (P0, 2026-12-04 review).
--
-- Until now the SFTP client used ssh.InsecureIgnoreHostKey(): any host that answered on the
-- endpoint's address was trusted, so an attacker who could redirect the connection (DNS, ARP,
-- a compromised resolver, a hostile network) received the mount's username and password and
-- served arbitrary bytes. SSH key exchange does not compensate for that — it protects the
-- channel, not the identity of the far end.
--
-- host_key stores the pin as an OpenSSH "SHA256:<base64>" fingerprint, which is what
-- `ssh-keyscan` and `ssh-keygen -lf` print, so an operator can copy it without converting
-- formats. Empty means "not yet pinned": the mount policy decides whether that is refused
-- (the default) or captured on first use with an audit row.
--
-- Additive and nullable-defaulted: existing rows keep working at the storage layer, and the
-- policy decides what an unpinned mount may do. No data is rewritten.
ALTER TABLE mounts ADD COLUMN IF NOT EXISTS host_key text NOT NULL DEFAULT '';

COMMENT ON COLUMN mounts.host_key IS
    'Pinned SSH host key as an OpenSSH SHA256 fingerprint; empty means unpinned (policy decides).';
