CREATE TABLE IF NOT EXISTS ts_resource_search_terms (
 term VARBINARY(100) NOT NULL,
 resource_id BIGINT UNSIGNED NOT NULL,
 weight TINYINT UNSIGNED NOT NULL,
 PRIMARY KEY (term, resource_id),
 KEY idx_resource_search_terms_resource (resource_id),
 CONSTRAINT fk_resource_search_terms_resource FOREIGN KEY (resource_id) REFERENCES ts_resources(id) ON DELETE CASCADE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS ts_resource_search_state (
 id TINYINT UNSIGNED NOT NULL PRIMARY KEY,
 last_resource_id BIGINT UNSIGNED NOT NULL
) ENGINE=InnoDB;

INSERT IGNORE INTO ts_resource_search_state (id, last_resource_id) VALUES (1, 0);
