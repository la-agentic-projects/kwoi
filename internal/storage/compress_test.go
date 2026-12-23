package storage

import (
	"bytes"
	"strings"
	"testing"
)

func pending(t *testing.T, extra string) *Object {
	t.Helper()
	data := []byte(`{"metadata":{"name":"web-1","namespace":"app","uid":"u1","resourceVersion":"` + RVSentinel + `"` + extra + `},"spec":{"containers":[{"name":"app","image":"registry.example/app:1.0.0"}]},"status":{"phase":"Running"}}`)
	o, err := PrepareObject(data, "app", "web-1", "u1", nil)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func want(rv, extra string) string {
	return `{"metadata":{"name":"web-1","namespace":"app","uid":"u1","resourceVersion":"` + rv + `"` + extra + `},"spec":{"containers":[{"name":"app","image":"registry.example/app:1.0.0"}]},"status":{"phase":"Running"}}`
}

func TestCompressedObjects(t *testing.T) {
	for _, on := range []bool{false, true} {
		if err := SetCompression(on); err != nil {
			t.Fatal(err)
		}
		p := pending(t, "")
		p.Compress()
		if p.z != on {
			t.Fatalf("compression %v: z=%v", on, p.z)
		}
		if got := string(p.Bytes()); got != want(RVSentinel, "") { // pending objects read back their input
			t.Fatalf("pending: %s", got)
		}
		o := p.Finalize(12345)
		if got := string(o.Bytes()); got != want("12345", "") {
			t.Fatalf("compression %v: %s", on, got)
		}
		if o.Size() < len(want("12345", "")) {
			t.Fatalf("size %d is not an upper bound", o.Size())
		}
		if on && o.StoredSize() >= len(want("12345", "")) {
			t.Fatalf("not compressed: %d bytes", o.StoredSize())
		}
		if got := string(o.AppendBytes([]byte("xx"))); got != "xx"+want("12345", "") {
			t.Fatalf("append: %s", got)
		}
		prefix := []byte(`{"kind":"Pod","apiVersion":"v1",`)
		if got := string(o.AppendWithPrefix([]byte("> "), prefix)); got != "> "+`{"kind":"Pod","apiVersion":"v1",`+want("12345", "")[1:] {
			t.Fatalf("with prefix: %s", got)
		}
		// DELETED events: new RV, JSON keeps the deleted object's resourceVersion (also when
		// derived twice).
		d := o.WithRV(12346).WithRV(12347)
		if d.RV != 12347 || string(d.Bytes()) != want("12345", "") {
			t.Fatalf("deleted: %d %s", d.RV, d.Bytes())
		}
		// Dry-run creates finalize at resourceVersion 0.
		if got := string(pending(t, "").Finalize(0).Bytes()); got != want("0", "") {
			t.Fatalf("finalize(0): %s", got)
		}
		ts := pending(t, `,"deletionTimestamp":"2026-12-23T00:00:00Z"`)
		if !ts.Terminating() || !ts.Finalize(7).Terminating() || o.Terminating() {
			t.Fatal("terminating flag")
		}
		// Finalize of an already stored object is not compressed again.
		o.Compress()
		if string(o.Bytes()) != want("12345", "") {
			t.Fatal("stored object changed by Compress")
		}
	}
	_ = SetCompression(false)
}

func TestCompressedObjectsConcurrent(t *testing.T) {
	if err := SetCompression(true); err != nil {
		t.Fatal(err)
	}
	defer SetCompression(false)
	done := make(chan string, 8)
	for g := 0; g < 8; g++ {
		go func() {
			var b bytes.Buffer
			for i := 0; i < 500; i++ {
				o := pending(t, `,"labels":{"i":"`+strings.Repeat("x", i%50)+`"}`).Finalize(uint64(i + 1))
				b.Reset()
				b.Write(o.Bytes())
				if !bytes.Contains(b.Bytes(), []byte(`"resourceVersion":"`)) || bytes.Contains(b.Bytes(), []byte(RVSentinel)) {
					done <- b.String()
					return
				}
			}
			done <- ""
		}()
	}
	for g := 0; g < 8; g++ {
		if s := <-done; s != "" {
			t.Fatal(s)
		}
	}
}

func BenchmarkObjectRead(b *testing.B) {
	for _, on := range []bool{false, true} {
		_ = SetCompression(on)
		data := []byte(want(RVSentinel, ""))
		p, _ := PrepareObject(data, "app", "web-1", "u1", nil)
		o := p.Finalize(99)
		name := map[bool]string{false: "plain", true: "compressed"}[on]
		b.Run(name+"/append", func(b *testing.B) {
			buf := make([]byte, 0, 4096)
			for b.Loop() {
				buf = o.AppendBytes(buf[:0])
			}
		})
		b.Run(name+"/finalize", func(b *testing.B) {
			for b.Loop() {
				p, _ := PrepareObject(data, "app", "web-1", "u1", nil)
				p.Finalize(99)
			}
		})
	}
	_ = SetCompression(false)
}
