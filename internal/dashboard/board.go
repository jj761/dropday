package dashboard

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	keepEvents = 40
	maxText    = 200
	maxSamples = 5
	maxSales   = 20
	// crowdLife is how long numbers about the crowd are shown. Old ones would look like a sale that stands still.
	crowdLife = 3 * time.Second
)

// Crowd is what the simulator says about its buyers. It is only for show: no check ever reads it.
type Crowd struct {
	Sale       string        `json:"sale"`
	Active     int           `json:"active"`     // buyers who are there now
	PerSecond  int           `json:"per_second"` // requests
	GotUnit    int           `json:"got_unit"`   // orders made
	ToldRetry  int           `json:"told_retry"` // answers "nothing free right now" or "busy"
	ToldSold   int           `json:"told_sold"`  // answers "sold out"
	Samples    []CrowdSample `json:"samples"`    // a few of the latest answers
	receivedAt time.Time
}

// CrowdSample is one buyer's answer.
type CrowdSample struct {
	User    string `json:"user"`
	Outcome string `json:"outcome"`
	Unit    int    `json:"unit,omitempty"`
}

// Event is something that bench did, for the ticker.
type Event struct {
	N    int       `json:"n"`
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// board holds what others post to the dashboard.
type board struct {
	mu     sync.Mutex
	crowds map[string]Crowd
	events []Event
	count  int
}

func (b *board) crowd(sale string) *Crowd {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := b.crowds[sale]
	if !ok || time.Since(c.receivedAt) > crowdLife {
		return nil
	}
	return &c
}

func (b *board) recent() []Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]Event{}, b.events...)
}

func (b *board) postCrowd(rw http.ResponseWriter, r *http.Request) {
	var c Crowd
	if json.NewDecoder(http.MaxBytesReader(rw, r.Body, 4096)).Decode(&c) != nil || !ValidDir(c.Sale) || len(c.Samples) > maxSamples {
		http.Error(rw, "invalid crowd", http.StatusBadRequest)
		return
	}
	c.receivedAt = time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	for sale, old := range b.crowds {
		if time.Since(old.receivedAt) > crowdLife {
			delete(b.crowds, sale)
		}
	}
	if _, known := b.crowds[c.Sale]; !known && len(b.crowds) >= maxSales {
		http.Error(rw, "too many sales", http.StatusTooManyRequests)
		return
	}
	b.crowds[c.Sale] = c
	rw.WriteHeader(http.StatusNoContent)
}

func (b *board) postEvent(rw http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	if json.NewDecoder(http.MaxBytesReader(rw, r.Body, 4096)).Decode(&in) != nil || in.Text == "" || utf8.RuneCountInString(in.Text) > maxText {
		http.Error(rw, "text is required, with at most 200 characters", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.count++
	b.events = append(b.events, Event{b.count, time.Now(), in.Text})
	b.events = b.events[max(0, len(b.events)-keepEvents):]
	rw.WriteHeader(http.StatusNoContent)
}
