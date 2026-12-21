-- Ids are depth-first (pre-order), so a subtree is the id range [id, last].
CREATE TABLE node(
  id          INTEGER PRIMARY KEY,
  last        INTEGER NOT NULL,
  parent      INTEGER NOT NULL,
  name        TEXT    NOT NULL,
  dir         INTEGER NOT NULL,
  outermost   INTEGER NOT NULL,
  scan_size   INTEGER NOT NULL,
  size        INTEGER NOT NULL,
  ctime       INTEGER NOT NULL,
  fingerprint INTEGER NOT NULL,
  path        TEXT
);

CREATE TABLE scan(root TEXT NOT NULL, scanned_at INTEGER NOT NULL);

CREATE TABLE pruned(id INTEGER PRIMARY KEY);

CREATE VIEW entry AS
SELECT n.id, n.last, n.parent, n.name, n.dir, n.outermost, n.scan_size, n.size, n.ctime, n.fingerprint,
       coalesce(n.path, rtrim(p.path, '/') || '/' || n.name) AS path
FROM node n LEFT JOIN node p ON p.id = n.parent;

-- Pruned subtrees never nest: ids inside a pruned subtree are ignored,
-- and pruning a subtree first unprunes everything inside it.
CREATE TRIGGER prune_inside BEFORE INSERT ON pruned
WHEN EXISTS (SELECT 1 FROM pruned JOIN node a USING(id) WHERE NEW.id BETWEEN a.id AND a.last)
BEGIN
  SELECT RAISE(IGNORE);
END;

CREATE TRIGGER prune AFTER INSERT ON pruned
BEGIN
  DELETE FROM pruned WHERE id > NEW.id AND id <= (SELECT last FROM node WHERE id = NEW.id);
  UPDATE node SET size = size - (SELECT size FROM node WHERE id = NEW.id)
  WHERE id IN (
    WITH RECURSIVE up(id) AS (
      SELECT parent FROM node WHERE id = NEW.id
      UNION ALL SELECT parent FROM node JOIN up USING(id) WHERE parent > 0)
    SELECT id FROM up);
  UPDATE node SET size = 0 WHERE id BETWEEN NEW.id AND (SELECT last FROM node WHERE id = NEW.id);
END;

CREATE TRIGGER unprune AFTER DELETE ON pruned
BEGIN
  UPDATE node SET size = scan_size WHERE id BETWEEN OLD.id AND (SELECT last FROM node WHERE id = OLD.id);
  UPDATE node SET size = size + (SELECT size FROM node WHERE id = OLD.id)
  WHERE id IN (
    WITH RECURSIVE up(id) AS (
      SELECT parent FROM node WHERE id = OLD.id
      UNION ALL SELECT parent FROM node JOIN up USING(id) WHERE parent > 0)
    SELECT id FROM up);
END;
