package memory

import "kwoi.dev/kwoi/internal/storage"

// ring is a bounded FIFO of events that grows on demand up to its capacity limit, so idle
// clusters do not pre-allocate history slots.
type ring struct {
	buf   []*storage.Event
	head  int
	count int
}

// push appends ev; when the ring is full the oldest event is evicted and its RV returned.
func (r *ring) push(ev *storage.Event, limit int) (droppedRV uint64, dropped bool) {
	if r.count == len(r.buf) {
		if len(r.buf) < limit {
			n := len(r.buf) * 2
			if n == 0 {
				n = 8
			}
			if n > limit {
				n = limit
			}
			nb := make([]*storage.Event, n)
			for i := 0; i < r.count; i++ {
				nb[i] = r.buf[(r.head+i)%len(r.buf)]
			}
			r.buf, r.head = nb, 0
		} else {
			old := r.pop()
			droppedRV, dropped = old.Object.RV, true
		}
	}
	r.buf[(r.head+r.count)%len(r.buf)] = ev
	r.count++
	return
}

func (r *ring) front() *storage.Event {
	if r.count == 0 {
		return nil
	}
	return r.buf[r.head]
}

func (r *ring) pop() *storage.Event {
	e := r.buf[r.head]
	r.buf[r.head] = nil
	r.head = (r.head + 1) % len(r.buf)
	r.count--
	if r.count == 0 && len(r.buf) > 8 {
		// Release memory of idle clusters' history.
		r.buf, r.head = nil, 0
	}
	return e
}

// each iterates events oldest first.
func (r *ring) each(f func(*storage.Event)) {
	for i := 0; i < r.count; i++ {
		f(r.buf[(r.head+i)%len(r.buf)])
	}
}
