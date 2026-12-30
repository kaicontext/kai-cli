package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kaicontext/kai-engine/graph"
)

// openGraphWithoutRepeatedIndexes makes a graph that has neither edges_src nor
// edges_type. Those indexes repeat the start of larger ones, and take up about
// a tenth of the graph. Older engines create them when they open a new graph,
// so this drops them: what a test finds afterwards, this package created.
func openGraphWithoutRepeatedIndexes(t *testing.T, dir string) *graph.DB {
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
	if _, err := db.Exec(`DROP INDEX IF EXISTS edges_src; DROP INDEX IF EXISTS edges_type`); err != nil {
		t.Fatalf("dropping indexes: %v", err)
	}
	return db
}

func assertNoRepeatedIndexes(t *testing.T, db *graph.DB) {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name IN ('edges_src', 'edges_type')`).Scan(&count); err != nil {
		t.Fatalf("reading indexes: %v", err)
	}
	if count != 0 {
		t.Errorf("the schema created %d of the indexes edges_src and edges_type, want none", count)
	}
}

func TestApplyDBSchemaCreatesNoRepeatedIndexes(t *testing.T) {
	db := openGraphWithoutRepeatedIndexes(t, t.TempDir())
	if err := applyDBSchema(db); err != nil {
		t.Fatalf("applying schema: %v", err)
	}
	assertNoRepeatedIndexes(t, db)
}

func TestInitCreatesNoRepeatedIndexes(t *testing.T) {
	dir := initTestRepo(t, 1)
	db := openGraphWithoutRepeatedIndexes(t, filepath.Join(dir, ".kai"))

	oldForce := initForce
	initForce = true // the graph already exists
	t.Cleanup(func() { initForce = oldForce })
	runInitInRepo(t, true)

	assertNoRepeatedIndexes(t, db)
}
