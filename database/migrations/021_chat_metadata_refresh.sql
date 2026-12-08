CREATE TABLE IF NOT EXISTS ts_bot_chat_refresh_jobs (
 id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
 bot_id BIGINT NOT NULL,
 chat_id BIGINT NOT NULL,
 chat_type VARCHAR(16) NOT NULL,
 hint_url VARCHAR(255) NOT NULL DEFAULT '',
 requested_by BIGINT NOT NULL DEFAULT 0,
 request_message_id BIGINT NOT NULL,
 state VARCHAR(12) NOT NULL DEFAULT 'pending',
 attempts TINYINT UNSIGNED NOT NULL DEFAULT 0,
 not_before BIGINT NOT NULL DEFAULT 0,
 lease_until BIGINT NOT NULL DEFAULT 0,
 lease_token CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
 requested_at BIGINT NOT NULL,
 completed_at BIGINT NOT NULL DEFAULT 0,
 resource_id BIGINT UNSIGNED NULL,
 last_error VARCHAR(500) NOT NULL DEFAULT '',
 created_at DATETIME NOT NULL,
 updated_at DATETIME NOT NULL,
 UNIQUE KEY uq_chat_refresh(bot_id,chat_id),
 KEY idx_chat_refresh_pending(bot_id,state,not_before,id),
 KEY idx_chat_refresh_lease(bot_id,state,lease_until,id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS ts_bot_chat_refresh_gates (
 bot_id BIGINT NOT NULL PRIMARY KEY,
 next_action_at BIGINT NOT NULL DEFAULT 0
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS ts_telegram_chat_resources (
 chat_id BIGINT NOT NULL PRIMARY KEY,
 resource_id BIGINT UNSIGNED NOT NULL,
 bound_url_hash CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 updated_at DATETIME NOT NULL,
 KEY idx_telegram_chat_resource(resource_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
