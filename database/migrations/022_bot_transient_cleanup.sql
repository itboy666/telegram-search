CREATE TABLE IF NOT EXISTS ts_bot_transient_messages (
 id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
 bot_id BIGINT NOT NULL,
 chat_id BIGINT NOT NULL,
 message_id BIGINT NOT NULL,
 source_message_id BIGINT NOT NULL,
 due_at BIGINT NOT NULL,
 next_attempt_at BIGINT NOT NULL,
 expires_at BIGINT NOT NULL,
 attempts INT UNSIGNED NOT NULL DEFAULT 0,
 state VARCHAR(12) NOT NULL DEFAULT 'pending',
 lease_token CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
 lease_until BIGINT NOT NULL DEFAULT 0,
 last_error VARCHAR(500) NOT NULL DEFAULT '',
 created_at DATETIME NOT NULL,
 updated_at DATETIME NOT NULL,
 UNIQUE KEY uq_transient_message(bot_id,chat_id,message_id),
 KEY idx_transient_due(bot_id,state,next_attempt_at,lease_until),
 KEY idx_transient_expiry(bot_id,expires_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS ts_bot_transient_cleanup_gates (
 bot_id BIGINT NOT NULL PRIMARY KEY,
 next_claim_at BIGINT NOT NULL DEFAULT 0,
 blocked_until BIGINT NOT NULL DEFAULT 0
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
