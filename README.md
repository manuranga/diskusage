# diskusage

`diskusage` scans a directory tree into a SQLite database. You then explore it with any SQLite tool, find what is taking space, plan what to delete, and delete it. Design notes for contributors are in [MAINTAINERS.md](MAINTAINERS.md).

## Install

```sh
go install github.com/manuranga/diskusage@latest
```

## Scan

```sh
diskusage ~/        # writes ./diskusage.db; default path is .
sqlite3 diskusage.db
```

A rescan replaces the database, including your pruning plan.

In `sqlite3`, `.mode box` gives readable tables. `.mode list` gives plain output for piping. Sizes are stored in bytes, so the samples show `round(size/1e9, 2) AS gb`.

Stored paths are absolute with symlinks resolved; on macOS, `/tmp` is `/private/tmp`. To see what was scanned and when:

```sql
SELECT root, datetime(scanned_at, 'unixepoch', 'localtime') FROM scan;
```

## What is in the database

`node` has one row per file or directory:

| Column | Meaning |
|---|---|
| `id`, `last` | Everything under an entry has an id in `id..last`. |
| `parent` | Id of the containing directory. |
| `name` | Base name. |
| `dir` | 1 for directories. |
| `size` | Bytes on disk including contents, minus anything you pruned. |
| `scan_size` | Same, ignoring pruning. |
| `outermost` | 1 if no enclosing directory has the same name. |
| `ctime` | Last time anything inside changed, in Unix seconds. Copying or extracting counts as a change. |
| `fingerprint` | Equal for copies with the same content, even if renamed. For files it is the length; for directories it covers the names and lengths of everything inside. |
| `path` | Absolute path; directories only. |

`entry` is the same with `path` filled in for files too. Use `node` when looking up a directory by path, because it is indexed. Use `entry` when you want to print paths.

`scan` holds the scan `root` and `scanned_at` time.

`pruned` lists entries you plan to delete.

Throughout the samples, replace `/Users/me/proj` with a directory of yours.

## What is big here?

Contents of a directory, largest first:

```sql
SELECT round(size/1e9, 2) AS gb, name, dir
FROM node
WHERE parent = (SELECT id FROM node WHERE path = '/Users/me/proj')
ORDER BY size DESC LIMIT 20;
```

Largest files:

```sql
SELECT round(size/1e9, 2) AS gb, path
FROM entry WHERE dir = 0
ORDER BY size DESC LIMIT 20;
```

## Where exactly is the space?

Hotspots are the deepest entries that are still at least 1 GB. They never overlap, so each one is a concrete thing to look at:

```sql
SELECT round(n.size/1e9, 2) AS gb, n.path
FROM entry n
WHERE n.size >= 1e9
  AND NOT EXISTS (SELECT 1 FROM node c WHERE c.parent = n.id AND c.size >= 1e9)
ORDER BY n.size DESC LIMIT 20;
```

## Limit any query to one directory

Join the directory as `s` and keep ids in its range. Here are hotspots under a directory, using 5% of its size as the threshold:

```sql
SELECT round(n.size/1e9, 2) AS gb, n.path
FROM node s JOIN entry n ON n.id BETWEEN s.id AND s.last
WHERE s.path = '/Users/me/proj'
  AND n.size >= s.size * 0.05
  AND NOT EXISTS (SELECT 1 FROM node c WHERE c.parent = n.id AND c.size >= s.size * 0.05)
ORDER BY n.size DESC LIMIT 20;
```

Largest files under a directory:

```sql
SELECT round(f.size/1e9, 2) AS gb, f.path
FROM node s JOIN entry f ON f.id BETWEEN s.id AND s.last
WHERE s.path = '/Users/me/proj' AND f.dir = 0
ORDER BY f.size DESC LIMIT 20;
```

## What has not been touched in a while?

The largest directories with no change inside for 180 days, whose parent did change. These are forgotten corners inside active areas:

```sql
SELECT round(n.size/1e9, 2) AS gb, date(n.ctime, 'unixepoch') AS changed, n.path
FROM node n JOIN node p ON p.id = n.parent, scan
WHERE n.dir AND n.size >= 1e8
  AND n.ctime < scanned_at - 180*86400 AND p.ctime >= scanned_at - 180*86400
ORDER BY n.size DESC LIMIT 20;
```

Space by year of last change:

```sql
SELECT strftime('%Y', n.ctime, 'unixepoch') AS year, round(sum(n.size)/1e9, 2) AS gb
FROM node s JOIN node n ON n.id BETWEEN s.id AND s.last
WHERE s.path = '/Users/me/proj' AND n.dir = 0
GROUP BY year ORDER BY year;
```

The time is ctime, so moving or `chmod`-ing old things makes them look recent. Nothing looks older than it is.

## Recurring junk: node_modules, target, .cache, …

Directory names that repeat, by total size. Nested copies of the same name are not counted twice. Different names can still overlap: `dist` folders inside `node_modules` count toward both. For an exact total across names, use a [what-if](#try-before-you-commit).


```sql
SELECT round(sum(size)/1e9, 2) AS gb, count(*) AS copies, name
FROM node WHERE dir AND outermost
GROUP BY name HAVING copies > 1
ORDER BY sum(size) DESC LIMIT 20;
```

Every copy of one name:

```sql
SELECT round(size/1e9, 2) AS gb, path
FROM node WHERE dir AND outermost AND name = 'node_modules'
ORDER BY size DESC;
```

Space by file extension:

```sql
SELECT round(sum(size)/1e9, 2) AS gb, count(*) AS files,
       lower(replace(name, rtrim(name, replace(name, '.', '')), '')) AS ext
FROM node WHERE dir = 0 AND name GLOB '?*.*'
GROUP BY ext ORDER BY gb DESC LIMIT 20;
```

## Duplicates

Duplicate directories, outermost copies only. Copies inside a duplicated parent are folded into the parent's group:

```sql
WITH d AS (
  SELECT id, parent, fingerprint, scan_size, path,
         count(*) OVER (PARTITION BY fingerprint) AS copies
  FROM node WHERE dir AND scan_size >= 1e8)
SELECT round(max(d.scan_size) * (d.copies - 1)/1e9, 2) AS gb_extra, d.copies,
       d.fingerprint, min(d.path) AS example
FROM d LEFT JOIN d p ON p.id = d.parent
WHERE d.copies > 1 AND coalesce(p.copies, 1) = 1
GROUP BY d.fingerprint ORDER BY gb_extra DESC LIMIT 20;
```

Every copy of one fingerprint, taken from the query above:

```sql
SELECT round(scan_size/1e9, 2) AS gb, date(ctime, 'unixepoch') AS changed, path
FROM entry WHERE fingerprint = -1234567890123456789;
```

Duplicate files (same name and length):

```sql
SELECT round((sum(scan_size) - max(scan_size))/1e9, 2) AS gb_extra, count(*) AS copies,
       name, min(path) AS example
FROM entry WHERE dir = 0 AND scan_size >= 1e7
GROUP BY name, fingerprint HAVING copies > 1
ORDER BY gb_extra DESC LIMIT 20;
```

Caveats:
- Matching uses names and lengths, not content. Check before deleting.
- Groups can nest: a duplicated `downloads` folder may also contain a duplicated distribution, and both show up with overlapping `gb_extra`.
- On macOS, Finder Duplicate and `cp -c` make clones that share disk blocks. Deleting a clone frees less than its size suggests.

## Plan a cleanup

Pruning marks an entry for deletion without touching the disk. Its `size` and its contents' sizes become 0, and every enclosing directory shrinks. All the queries above then show what would remain.

Mark directories or files:

```sql
INSERT INTO pruned SELECT id FROM node WHERE path = '/Users/me/proj/old-build';
INSERT INTO pruned SELECT id FROM node WHERE dir AND outermost AND name = 'node_modules';
INSERT INTO pruned SELECT id FROM entry WHERE path = '/Users/me/proj/big.iso';  -- files: slower, scans all entries
```

Marking something inside a pruned entry does nothing. Marking a parent of pruned entries replaces them.

Review the plan and the space it frees:

```sql
SELECT round(scan_size/1e9, 2) AS gb, path FROM pruned JOIN entry USING(id) ORDER BY scan_size DESC;
SELECT round(sum(scan_size)/1e9, 2) AS gb FROM pruned JOIN node USING(id);
SELECT round(size/1e9, 2) AS gb_remaining FROM node WHERE id = 1;
```

Undo:

```sql
DELETE FROM pruned WHERE id = (SELECT id FROM node WHERE path = '/Users/me/proj/old-build');
DELETE FROM pruned;  -- everything
```

### Try before you commit

Prune inside a transaction, look, then roll back. Nested entries are absorbed, so this gives the exact space that rebuildable folders take, by name:

```sql
BEGIN;
INSERT INTO pruned SELECT id FROM node
WHERE dir AND outermost AND name IN ('node_modules', 'target', '.gradle', '.terraform', '.venv', '__pycache__', '.next');
SELECT name, round(sum(scan_size)/1e9, 2) AS gb, count(*) AS dirs
FROM pruned JOIN node USING(id) GROUP BY name ORDER BY gb DESC;
ROLLBACK;
```

Replace `ROLLBACK` with `COMMIT` to keep the plan.

## Delete

Export the plan, review it, then delete and rescan:

```sh
sqlite3 diskusage.db "SELECT path FROM pruned JOIN entry USING(id)" > plan.txt
less plan.txt
tr '\n' '\0' < plan.txt | xargs -0 rm -rf
diskusage ~/
```

Paths containing newlines would break this pipeline; they are rare.
