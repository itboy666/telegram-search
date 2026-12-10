CREATE TABLE IF NOT EXISTS ts_catalog_versions (
 id TINYINT UNSIGNED NOT NULL PRIMARY KEY,
 version BIGINT UNSIGNED NOT NULL DEFAULT 1
) ENGINE=InnoDB;

INSERT IGNORE INTO ts_catalog_versions(id,version) VALUES(1,1);

CREATE TABLE IF NOT EXISTS ts_catalog_cache (
 cache_key CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 version BIGINT UNSIGNED NOT NULL,
 payload MEDIUMTEXT NOT NULL,
 expires_at DATETIME NOT NULL,
 PRIMARY KEY(cache_key),
 KEY idx_catalog_cache_expiry(expires_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
