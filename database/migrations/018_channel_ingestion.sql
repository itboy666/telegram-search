CREATE TABLE IF NOT EXISTS ts_bot_channels (
 bot_id BIGINT NOT NULL,
 chat_id BIGINT NOT NULL,
 username VARCHAR(80) NOT NULL,
 title VARCHAR(255) NOT NULL,
 enabled TINYINT UNSIGNED NOT NULL DEFAULT 1,
 next_action_at BIGINT NOT NULL DEFAULT 0,
 last_error VARCHAR(500) NOT NULL DEFAULT '',
 created_at DATETIME NOT NULL,
 updated_at DATETIME NOT NULL,
 PRIMARY KEY(bot_id,chat_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS ts_bot_channel_posts (
 id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
 bot_id BIGINT NOT NULL,
 chat_id BIGINT NOT NULL,
 message_id BIGINT NOT NULL,
 post_key VARCHAR(100) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 resource_id BIGINT UNSIGNED NULL,
 last_update_id BIGINT NOT NULL DEFAULT 0,
 last_edit_date BIGINT NOT NULL DEFAULT 0,
 content_hash CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
 notice_message_id BIGINT NULL,
 notice_state VARCHAR(20) NOT NULL DEFAULT 'pending',
 notice_delete_at BIGINT NOT NULL DEFAULT 0,
 next_attempt_at BIGINT NOT NULL DEFAULT 0,
 lease_until BIGINT NOT NULL DEFAULT 0,
 attempts INT UNSIGNED NOT NULL DEFAULT 0,
 last_error VARCHAR(500) NOT NULL DEFAULT '',
 created_at DATETIME NOT NULL,
 updated_at DATETIME NOT NULL,
 UNIQUE KEY uq_channel_post(bot_id,chat_id,post_key),
 UNIQUE KEY uq_channel_message(bot_id,chat_id,message_id),
 KEY idx_channel_notice(bot_id,notice_state,next_attempt_at,lease_until),
 KEY idx_channel_notice_message(bot_id,chat_id,notice_message_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
