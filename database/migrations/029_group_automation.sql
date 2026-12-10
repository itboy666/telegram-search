CREATE TABLE IF NOT EXISTS ts_bot_group_announcements (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  group_id BIGINT UNSIGNED NOT NULL,
  bot_id BIGINT UNSIGNED NOT NULL,
  title VARCHAR(80) NOT NULL,
  content TEXT NOT NULL,
  enabled TINYINT UNSIGNED NOT NULL DEFAULT 1,
  schedule_type VARCHAR(8) NOT NULL,
  interval_minutes SMALLINT UNSIGNED NOT NULL DEFAULT 60,
  daily_time CHAR(5) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
  next_run_at DATETIME NULL,
  ready_at BIGINT UNSIGNED NULL,
  last_sent_at DATETIME NULL,
  last_error VARCHAR(255) NOT NULL DEFAULT '',
  retry_count TINYINT UNSIGNED NOT NULL DEFAULT 0,
  lease_token CHAR(32) CHARACTER SET ascii COLLATE ascii_bin NULL,
  create_key CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
  created_at DATETIME NOT NULL,
  updated_at DATETIME NOT NULL,
  UNIQUE KEY uq_group_announcement_command (group_id,create_key),
  KEY idx_group_announcement_due (bot_id,enabled,ready_at,id),
  CONSTRAINT fk_group_announcement_group FOREIGN KEY (group_id) REFERENCES ts_bot_groups(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS ts_bot_group_announcement_gates (
  bot_id BIGINT UNSIGNED NOT NULL,
  group_id BIGINT UNSIGNED NOT NULL,
  next_at BIGINT UNSIGNED NOT NULL,
  PRIMARY KEY (bot_id,group_id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS ts_bot_group_reply_rules (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  group_id BIGINT UNSIGNED NOT NULL,
  bot_id BIGINT UNSIGNED NOT NULL,
  chat_id BIGINT NOT NULL,
  keyword VARCHAR(100) NOT NULL,
  keyword_normalized VARCHAR(200) NOT NULL,
  keyword_hash CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  match_mode VARCHAR(8) NOT NULL DEFAULT 'fuzzy',
  content TEXT NOT NULL,
  enabled TINYINT UNSIGNED NOT NULL DEFAULT 1,
  hit_count BIGINT UNSIGNED NOT NULL DEFAULT 0,
  last_hit_at BIGINT UNSIGNED NOT NULL DEFAULT 0,
  created_by BIGINT UNSIGNED NOT NULL DEFAULT 0,
  updated_by BIGINT UNSIGNED NOT NULL DEFAULT 0,
  created_at DATETIME NOT NULL,
  updated_at DATETIME NOT NULL,
  UNIQUE KEY uq_group_reply_keyword (group_id,match_mode,keyword_hash),
  KEY idx_group_reply_match (bot_id,chat_id,enabled,id),
  CONSTRAINT fk_group_reply_group FOREIGN KEY (group_id) REFERENCES ts_bot_groups(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS ts_bot_group_reply_deliveries (
  bot_id BIGINT UNSIGNED NOT NULL,
  chat_id BIGINT NOT NULL,
  message_id BIGINT NOT NULL,
  rule_id BIGINT UNSIGNED NOT NULL,
  state VARCHAR(16) NOT NULL DEFAULT 'sending',
  not_before BIGINT UNSIGNED NOT NULL DEFAULT 0,
  reply_message_id BIGINT NOT NULL DEFAULT 0,
  last_error VARCHAR(255) NOT NULL DEFAULT '',
  created_at DATETIME NOT NULL,
  updated_at DATETIME NOT NULL,
  expires_at DATETIME NOT NULL,
  PRIMARY KEY (bot_id,chat_id,message_id),
  KEY idx_group_reply_delivery_expiry (expires_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

INSERT IGNORE INTO ts_settings(name,value) VALUES('group_announcement_free_limit','5');
