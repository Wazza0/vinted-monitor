package matcher

// SeenSet is a fixed-capacity FIFO deduplication set.
// Using an ID set instead of max-ID avoids missing items published out of ID order.
type SeenSet struct {
	ring  []int64
	seen  map[int64]struct{}
	pos   int
	count int
}

// NewSeenSet allocates a bounded set holding up to capacity item IDs.
func NewSeenSet(capacity int) *SeenSet {
	if capacity <= 0 {
		capacity = 1024
	}
	return &SeenSet{
		ring: make([]int64, capacity),
		seen: make(map[int64]struct{}, capacity),
	}
}

// Mark returns true the first time id is observed and false while it remains in the window.
func (s *SeenSet) Mark(id int64) bool {
	if _, exists := s.seen[id]; exists {
		return false
	}
	if s.count == len(s.ring) {
		evicted := s.ring[s.pos]
		delete(s.seen, evicted)
	} else {
		s.count++
	}
	s.ring[s.pos] = id
	s.seen[id] = struct{}{}
	s.pos = (s.pos + 1) % len(s.ring)
	return true
}

// Len returns the number of currently tracked IDs.
func (s *SeenSet) Len() int {
	return s.count
}
