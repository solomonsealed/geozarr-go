package geozarr

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A key that an object repeats keeps its first place and takes its last
// value, as in a Python dict, in objects below and above the size from
// which the parser indexes its keys.
func TestParseOrderedRepeatedKeys(t *testing.T) {
	for _, n := range []int{1, 2, indexedKeys - 1, indexedKeys, indexedKeys + 1, 3 * indexedKeys, 1000} {
		var doc strings.Builder
		var want Attrs
		add := func(key, value string) {
			if doc.Len() > 0 {
				doc.WriteString(",")
			}
			fmt.Fprintf(&doc, "%q:%s", key, value)
			want.Set(key, json.Number(value))
		}
		for i := range n {
			add("k"+strconv.Itoa(i), strconv.Itoa(i))
		}
		for i := 0; i < n; i += 3 {
			add("k"+strconv.Itoa(i), strconv.Itoa(-i-1))
		}
		add("last", "1")
		add("k0", "2")
		add("last", "3")
		got, err := parseOrdered([]byte("{" + doc.String() + "}"))
		if err != nil {
			t.Fatalf("%d keys: %v", n, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%d keys: parsed as %v, want %v", n, got, want)
		}
	}
}

// keys is a JSON array of objects that have n keys in all.
func keys(n, perObject int) []byte {
	var doc strings.Builder
	for i := range n {
		sep := ","
		if i%perObject == 0 {
			sep = "},{"
		}
		fmt.Fprintf(&doc, `%s"scene_%07d":0`, sep, i)
	}
	return []byte("[" + strings.TrimPrefix(doc.String(), "},") + "}]")
}

// One object of many keys, as in the consolidated metadata of a large
// store, takes about as long to parse as the same keys in small objects.
func TestParseOrderedManyKeys(t *testing.T) {
	const n = 20_000
	parse := func(perObject int) time.Duration {
		doc, best := keys(n, perObject), time.Hour
		for range 3 {
			start := time.Now()
			if _, err := parseOrdered(doc); err != nil {
				t.Fatal(err)
			}
			best = min(best, time.Since(start))
		}
		return best
	}
	one, small := parse(n), parse(10)
	t.Logf("%d keys: %v in one object, %v in objects of 10", n, one, small)
	if one > 8*small {
		t.Errorf("%d keys take %v in one object, and %v in objects of 10", n, one, small)
	}
}
