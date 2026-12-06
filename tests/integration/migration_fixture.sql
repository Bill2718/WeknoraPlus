\set ON_ERROR_STOP on
CREATE TABLE knowledges (id varchar(36) PRIMARY KEY, tenant_id integer NOT NULL, deleted_at timestamptz);
CREATE TABLE users (id varchar(36) PRIMARY KEY);
INSERT INTO knowledges (id,tenant_id) VALUES ('doc-a',1),('doc-b',2);
INSERT INTO users (id) VALUES ('user-a');
