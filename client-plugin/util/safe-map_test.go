package util

import (
	"fmt"
	"sync"
	"testing"
)

func TestSafeMapBasic(t *testing.T) {
	m := NewSafeMap()

	if _, ok := m.Get("missing"); ok {
		t.Fatal("Get on empty map should return ok=false")
	}
	if m.Len() != 0 {
		t.Fatalf("Len = %d, want 0", m.Len())
	}

	m.Set("a", 1)
	m.Set("b", 2)
	if v, ok := m.Get("a"); !ok || v.(int) != 1 {
		t.Fatalf("Get(a) = %v, %v", v, ok)
	}
	if m.Len() != 2 {
		t.Fatalf("Len = %d, want 2", m.Len())
	}

	m.Set("a", 10) // overwrite
	if v, _ := m.Get("a"); v.(int) != 10 {
		t.Fatalf("overwrite failed: %v", v)
	}

	m.Delete("a")
	if _, ok := m.Get("a"); ok {
		t.Fatal("Delete did not remove key")
	}
	m.Delete("not-exist") // must not panic
}

func TestSafeMapUpdate(t *testing.T) {
	m := NewSafeMap()
	n := 0
	m.Set("n", &n)

	if err := m.Update("n", func(v interface{}) error {
		*(v.(*int))++
		return nil
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if v, _ := m.Get("n"); *(v.(*int)) != 1 {
		t.Fatalf("Update did not mutate value: %v", v)
	}

	if err := m.Update("missing", func(interface{}) error { return nil }); err == nil {
		t.Fatal("Update on missing key should error")
	}

	sentinel := fmt.Errorf("boom")
	if err := m.Update("n", func(interface{}) error { return sentinel }); err != sentinel {
		t.Fatalf("Update should propagate fn error, got %v", err)
	}
}

func TestSafeMapGetAllSnapshot(t *testing.T) {
	m := NewSafeMap()
	m.Set("a", 1)
	snap := m.GetAll()

	m.Set("a", 2)
	m.Set("b", 3)

	if snap["a"].(int) != 1 {
		t.Fatal("snapshot should not reflect later mutations")
	}
	if _, ok := snap["b"]; ok {
		t.Fatal("snapshot should not contain keys added later")
	}
}

func TestSafeMapRange(t *testing.T) {
	m := NewSafeMap()
	for i := 0; i < 5; i++ {
		m.Set(fmt.Sprintf("k%d", i), i)
	}

	count := 0
	m.Range(func(string, interface{}) bool {
		count++
		return true
	})
	if count != 5 {
		t.Fatalf("Range visited %d, want 5", count)
	}

	count = 0
	m.Range(func(string, interface{}) bool {
		count++
		return false // stop early
	})
	if count != 1 {
		t.Fatalf("Range should stop early, visited %d", count)
	}
}

// TestSafeMapConcurrent exercises concurrent Set/Get/Update/Delete; run with -race.
func TestSafeMapConcurrent(t *testing.T) {
	m := NewSafeMap()
	const workers = 8
	const ops = 500

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < ops; i++ {
				key := fmt.Sprintf("k%d", i%10)
				switch i % 4 {
				case 0:
					m.Set(key, id)
				case 1:
					m.Get(key)
				case 2:
					_ = m.Update(key, func(v interface{}) error { return nil })
				case 3:
					m.GetAll()
				}
			}
		}(w)
	}
	wg.Wait()
}
