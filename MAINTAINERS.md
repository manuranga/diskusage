# diskusage

Scans a directory tree into a SQLite database, `diskusage.db`, built so that cleanup questions ("what is big?", "what can go?") are short, fast SQL queries. The database is the user interface; there is no query CLI. User-facing samples live in [README.md](README.md).

## Build

```sh
go build          # produces ./diskusage
./diskusage ~/    # writes ./diskusage.db
```

Pure Go (`modernc.org/sqlite`), no cgo. macOS and Linux (uses `syscall.Stat_t`).

## Layout

| File | Role |
|---|---|
| `main.go` | Argument handling and the filesystem walk. |
| `ctime_darwin.go`, `ctime_linux.go` | Reads ctime, whose `Stat_t` field name differs per OS. |
| `schema.sql` | Tables, the `entry` view, pruning triggers. Run before the walk. |
| `indexes.sql` | Indexes. Run after the walk, because building them once is much faster than maintaining them during millions of inserts. |

## Scan rules

- Size is bytes allocated on disk (`st_blocks * 512`), not file length, so sparse and compressed files count correctly.
- A hard-linked file counts once; later links get size 0.
- Time is ctime, not mtime. Archives and copies keep their original mtime (extracted files often show 1980), so mtime makes freshly downloaded things look ancient. ctime changes on every write, chmod, rename, copy, or extraction. It can make old things look recent, which is the safer error for cleanup.
- The walk stays on the root's filesystem. Mount points are recorded as directories but not entered.
- Symlinks are recorded as files and never followed.
- The root is resolved through symlinks (`/tmp` becomes `/private/tmp` on macOS), so all stored paths are canonical.
- The database file itself is skipped. It is deleted and rebuilt on every scan.
- Unreadable entries are reported on stderr and skipped.

## Schema

`node` has one row per filesystem entry.

| Column | Meaning |
|---|---|
| `id` | Depth-first (pre-order) number, starting at 1 for the root. |
| `last` | Largest id in this entry's subtree. The subtree is exactly `id BETWEEN n.id AND n.last`. |
| `parent` | Parent id; 0 for the root. |
| `name` | Base name. |
| `dir` | 1 for directories. |
| `outermost` | 1 if no ancestor directory has the same name. |
| `scan_size` | Bytes on disk, including the subtree, at scan time. Never changes. |
| `size` | `scan_size` minus pruned parts. Maintained by triggers. |
| `ctime` | Newest ctime in the subtree, in Unix seconds. |
| `fingerprint` | Content signature that ignores the entry's own name. For a file it is the file length. For a directory it is an FNV-64a hash of each child's name and fingerprint, in name order. |
| `path` | Absolute path; set for directories only. |

`entry` is a view over `node` that adds a full `path` for files (parent path + name).

`scan` has one row: `root` and `scanned_at` (Unix seconds). Age queries compare against `scanned_at`, not the current time, so they give the same answer however old the database is.

`pruned` holds the ids of subtrees the user plans to delete.

### Why it looks like this

Each choice exists to keep one family of queries simple and fast:

- **Pre-order ids with `last`.** "Everything under X" is a primary-key range scan with no recursion. This also enables scoping any query to a directory.
- **`size` already accounts for pruning.** All queries use one column and stay correct while the user plans a cleanup. Pruning cost is paid once, inside the trigger, not on every query.
- **`outermost` is computed during the walk.** Totals per repeated name (e.g. all `node_modules`) must not count nested copies twice. In SQL this is an expensive self-join; during the walk it is one counter per name on the current path.
- **`ctime` is the newest time in the subtree.** One comparison tells whether anything inside changed recently, so "big and untouched" is a plain filter.
- **`fingerprint` ignores the entry's own name.** Renamed copies of a directory (`proj`, `proj-copy`, `proj-fix-123`) still match, so duplicate directories are a `GROUP BY fingerprint`. To find duplicate files, users group by `name, fingerprint`, because file length alone is too coarse.
- **`path` is stored for directories only.** Directories are about 15% of entries, so path lookups get a unique index at about +25% database size. Storing every file path would roughly triple the database. The cost: looking up a file by path through `entry` is a full scan; users can use `parent` plus `name` instead.

### Indexes

| Index | Serves |
|---|---|
| `node_path` (partial, directories) | Path to id lookups. The partial index is used because `path = ?` implies `path IS NOT NULL`. |
| `node_parent` | Directory listings; the parent walk inside the triggers. |
| `node_size` | Largest files, hotspots (`size >= threshold`). |

Repeated-name totals, duplicate detection, and fingerprint lookups use full scans. Each takes well under 1 s on 2.5M entries, so `fingerprint` has no index.

### Pruning triggers

Invariant: pruned subtrees never nest. This keeps the size arithmetic to plain additions and subtractions.

- `prune_inside` (BEFORE INSERT) ignores an id that is inside, or equal to, an already pruned subtree.
- `prune` (AFTER INSERT) removes pruned ids inside the new subtree first. Their `unprune` triggers restore sizes. It then subtracts the subtree's size from each ancestor (a recursive walk up `parent`) and sets `size = 0` across the subtree (a primary-key range).
- `unprune` (AFTER DELETE) restores `size = scan_size` across the subtree, then adds the subtree's size back to each ancestor.

Cost is proportional to the subtree's entry count. Pruning all 116 `node_modules` (1M entries) takes about 1.5 s with a warm cache.

## Performance

These figures were measured on a scan of 2.5M entries (74 GB):

- The scan takes 90 s and produces a 311 MB database. The CPU is busy about 40% of that time; the rest is spent waiting on filesystem calls.
- Listings, largest files, hotspots, and stale directories finish in under 0.1 s.
- Repeated-name totals and duplicate files take about 0.3 s, and duplicate directories 0.7 s. Totals by file extension take 2 s (full scan with string functions).
- A what-if prune of all build-output folders (648 subtrees) takes 4 s.

## Testing

There are no automated tests. To check a change, scan a small fixture with nested same-name directories and a hard link, then verify sizes and the pruning round trip:

```sh
mkdir -p /tmp/t/a/node_modules/x/node_modules /tmp/t/b/node_modules
dd if=/dev/zero of=/tmp/t/a/big bs=1k count=1000 && ln /tmp/t/a/big /tmp/t/b/link
cp -R /tmp/t/a /tmp/t/a-copy
./diskusage /tmp/t
sqlite3 -box diskusage.db "SELECT * FROM node"   # a and a-copy share a fingerprint
sqlite3 diskusage.db "INSERT INTO pruned SELECT id FROM node WHERE dir; DELETE FROM pruned;
                      SELECT count(*) FROM node WHERE size <> scan_size"   # expect 0
```

## Limitations

- `outermost` is relative to the scan root. A repeated-name query scoped inside a `node_modules` misses the `node_modules` nested inside it.
- Sizes do not track changes on disk. Rescan after deleting.
- APFS clones (`cp -c`, Finder Duplicate) share blocks, but `stat` reports full size for each copy. Deleting a clone frees less than its size suggests, and this hits duplicates hardest. The scanner cannot tell clones apart.
- `fingerprint` compares names and lengths, not content. Two copies whose files differ only in content, at the same lengths, look identical.
- Duplicate groups can nest: a duplicated `downloads` folder contains a duplicated distribution, so their extra-space totals overlap.
