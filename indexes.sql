CREATE UNIQUE INDEX node_path ON node(path) WHERE path IS NOT NULL;
CREATE INDEX node_parent ON node(parent);
CREATE INDEX node_size ON node(size);
