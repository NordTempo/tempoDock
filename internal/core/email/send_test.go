package email

import (
	"testing"
	"time"
)

func TestRoomFreesAMinuteLater(t *testing.T) {
	var s Service
	start := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	if got := s.room(start); got != perMinute {
		t.Fatalf("an idle sender has room for %d, want %d", got, perMinute)
	}
	for i := range perMinute {
		s.recent = append(s.recent, start.Add(time.Duration(i)*time.Second/2))
	}
	if got := s.room(start.Add(30 * time.Second)); got != 0 {
		t.Fatalf("room %d after %d sends in 30 s", got, perMinute)
	}
	if got := s.room(start.Add(time.Minute + 5*time.Second)); got != 11 {
		t.Fatalf("room %d a minute after the first 11 sends, want 11", got)
	}
}
