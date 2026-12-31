package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kaicontext/kai-engine/graph"
)

// openGraphWithoutLinks makes a graph that has no edges table, and so none of
// its indexes. The engine creates them when it opens a new graph, and adds
// edges_type_dst every time it opens one, but it can't index a table that isn't
// there. So the indexes a test finds afterwards come from this package's schema.
func openGraphWithoutLinks(t *testing.T, dir string) *graph.DB {
	t.Helper()
	objectsPath := filepath.Join(dir, objectsDir)
	if err := os.MkdirAll(objectsPath, 0o755); err != nil {
		t.Fatalf("creating objects directory: %v", err)
	}
	db, err := graph.Open(filepath.Join(dir, dbFile), objectsPath)
	if err != nil {
		t.Fatalf("opening graph: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`DROP TABLE edges`); err != nil {
		t.Fatalf("dropping edges: %v", err)
	}
	return db
}

func hasIndex(t *testing.T, db *graph.DB, name string) bool {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, name).Scan(&count); err != nil {
		t.Fatalf("reading indexes: %v", err)
	}
	return count > 0
}

// assertLinkIndexes checks that the schema created edges_type_dst, which finds
// links by type, and neither edges_src nor edges_type. Those two repeat the
// start of larger indexes, and take up about a tenth of the graph.
func assertLinkIndexes(t *testing.T, db *graph.DB) {
	t.Helper()
	if !hasIndex(t, db, "edges_type_dst") {
		t.Error("the schema did not create the index edges_type_dst")
	}
	for _, name := range []string{"edges_src", "edges_type"} {
		if hasIndex(t, db, name) {
			t.Errorf("the schema created the index %s, which repeats a larger one", name)
		}
	}
}

func TestApplyDBSchemaCreatesNoRepeatedIndexes(t *testing.T) {
	db := openGraphWithoutLinks(t, t.TempDir())
	if err := applyDBSchema(db); err != nil {
		t.Fatalf("applying schema: %v", err)
	}
	assertLinkIndexes(t, db)
}

func TestInitCreatesNoRepeatedIndexes(t *testing.T) {
	// With KAI_DIR set, the capture would take its lock in that folder, not in
	// this test's, and write files there.
	t.Setenv("KAI_DIR", "")
	dir := initTestRepo(t, 1)
	kaiPath := filepath.Join(dir, ".kai")
	db := openGraphWithoutLinks(t, kaiPath)

	// Init ends with a capture, which opens the graph again. The engine would
	// then add edges_type_dst even if init's schema didn't. A capture stops
	// before opening the graph while another one holds this lock.
	releaseLock, err := acquireCaptureLock(kaiPath)
	if err != nil {
		t.Fatalf("locking captures: %v", err)
	}
	t.Cleanup(releaseLock)

	oldForce := initForce
	initForce = true // the graph already exists
	t.Cleanup(func() { initForce = oldForce })
	runInitInRepo(t, true)

	assertLinkIndexes(t, db)
}
