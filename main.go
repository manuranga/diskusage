package main

import (
	"database/sql"
	_ "embed"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

const dbFile = "diskusage.db"

//go:embed schema.sql
var schema string

//go:embed indexes.sql
var indexes string

func main() {
	if len(os.Args) > 2 || len(os.Args) == 2 && strings.HasPrefix(os.Args[1], "-") {
		die("usage: diskusage [path]   index path (default .) into ./%s\n", dbFile)
	}
	path := "."
	if len(os.Args) == 2 {
		path = os.Args[1]
	}
	scan(path)
}

type scanner struct {
	ins   *sql.Stmt
	next  int64
	dev   uint64
	seen  map[[2]uint64]bool
	names map[string]int // directory names on the path being walked
	skip  string
}

func scan(path string) {
	root := resolve(path)
	fi, err := os.Lstat(root)
	check(err)
	os.Remove(dbFile)
	db, err := sql.Open("sqlite", dbFile)
	check(err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec("PRAGMA journal_mode=OFF; PRAGMA synchronous=OFF;" + schema)
	check(err)
	_, err = db.Exec(`INSERT INTO scan VALUES (?, ?)`, root, time.Now().Unix())
	check(err)
	tx, err := db.Begin()
	check(err)
	ins, err := tx.Prepare(`INSERT INTO node VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	check(err)
	s := scanner{
		ins:   ins,
		next:  1,
		dev:   uint64(fi.Sys().(*syscall.Stat_t).Dev),
		seen:  map[[2]uint64]bool{},
		names: map[string]int{},
		skip:  resolve(dbFile),
	}
	total := s.walk(root, filepath.Base(root), 0, fi).size
	check(tx.Commit())
	_, err = db.Exec(indexes)
	check(err)
	fmt.Printf("%d entries, %s in %s\n", s.next-1, human(total), root)
}

// Fingerprint covers content, not the entry's own name: file length, or children's names and fingerprints.
type tree struct {
	size, ctime int64
	fingerprint uint64
}

func (s *scanner) walk(path, name string, parent int64, fi os.FileInfo) tree {
	id := s.next
	s.next++
	st := fi.Sys().(*syscall.Stat_t)
	t := tree{size: st.Blocks * 512, ctime: ctime(st), fingerprint: uint64(st.Size)}
	if !fi.IsDir() && st.Nlink > 1 {
		inode := [2]uint64{uint64(st.Dev), st.Ino}
		if s.seen[inode] {
			t.size = 0
		}
		s.seen[inode] = true
	}
	outermost := s.names[name] == 0
	var dirPath any
	if fi.IsDir() {
		dirPath = path
		var inner tree
		if uint64(st.Dev) == s.dev {
			s.names[name]++
			inner = s.walkDir(path, id)
			s.names[name]--
		}
		t = tree{t.size + inner.size, max(t.ctime, inner.ctime), inner.fingerprint}
	}
	_, err := s.ins.Exec(id, s.next-1, parent, name, fi.IsDir(), outermost, t.size, t.size, t.ctime, int64(t.fingerprint), dirPath)
	check(err)
	return t
}

func (s *scanner) walkDir(path string, id int64) (t tree) {
	h := fnv.New64a()
	entries, err := os.ReadDir(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	for _, e := range entries {
		p := filepath.Join(path, e.Name())
		fi, err := e.Info()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			continue
		}
		if p == s.skip {
			continue
		}
		c := s.walk(p, e.Name(), id, fi)
		t.size += c.size
		t.ctime = max(t.ctime, c.ctime)
		h.Write(binary.LittleEndian.AppendUint64(append([]byte(e.Name()), 0), c.fingerprint))
	}
	t.fingerprint = h.Sum64()
	return t
}

func resolve(path string) string {
	abs, err := filepath.Abs(path)
	check(err)
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}

func human(b int64) string {
	f, i := float64(b), 0
	for f >= 1024 && i < 4 {
		f /= 1024
		i++
	}
	return fmt.Sprintf("%.1f%c", f, "BKMGT"[i])
}

func check(err error) {
	if err != nil {
		die("%v\n", err)
	}
}

func die(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format, args...)
	os.Exit(1)
}
