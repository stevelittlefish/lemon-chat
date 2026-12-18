package webpage

import (
	"sync"
	"time"
)

// Entry is a fetched page kept for a conversation, so reading its sections
// doesn't download it again.
type Entry struct {
	Page *Page
	Raw  string // the body as fetched, for source reads
	used time.Time
	size int
}

type cacheKey struct {
	conv int64
	url  string
}

// Cache holds fetched pages per conversation in memory. Pages expire an hour
// (the TTL) after they were last read, and the least recently read go first
// when the total size passes the limit. A page that has gone is fetched again.
type Cache struct {
	mu       sync.Mutex
	ttl      time.Duration
	maxBytes int
	bytes    int
	entries  map[cacheKey]*Entry
	now      func() time.Time
}

// NewCache makes a cache keeping pages for ttl after their last use, up to
// maxBytes in total.
func NewCache(ttl time.Duration, maxBytes int) *Cache {
	return &Cache{ttl: ttl, maxBytes: maxBytes, entries: map[cacheKey]*Entry{}, now: time.Now}
}

// Get returns the page a conversation fetched from url (as requested, or as
// its final URL after redirects), or nil.
func (c *Cache) Get(conv int64, url string) *Entry {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expire()
	e := c.entries[cacheKey{conv, url}]
	if e == nil {
		for k, cand := range c.entries {
			if k.conv == conv && cand.Page.URL == url {
				e = cand
				break
			}
		}
	}
	if e != nil {
		e.used = c.now()
	}
	return e
}

// Latest returns the page a conversation read most recently, or nil. It is
// used to resolve a link written from the site root ("/wiki/X").
func (c *Cache) Latest(conv int64) *Entry {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expire()
	var latest *Entry
	for k, e := range c.entries {
		if k.conv == conv && (latest == nil || e.used.After(latest.used)) {
			latest = e
		}
	}
	return latest
}

// Put stores a page fetched from url for a conversation.
func (c *Cache) Put(conv int64, url string, e *Entry) {
	if c == nil {
		return
	}
	size := len(e.Raw)
	for _, s := range e.Page.Sections {
		size += len(s.Text)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	k := cacheKey{conv, url}
	if old := c.entries[k]; old != nil {
		c.bytes -= old.size
	}
	e.used, e.size = c.now(), size
	c.entries[k] = e
	c.bytes += size
	c.expire()
	for c.bytes > c.maxBytes && len(c.entries) > 1 {
		var oldest cacheKey
		var oldestE *Entry
		for k2, e2 := range c.entries {
			if e2 != e && (oldestE == nil || e2.used.Before(oldestE.used)) {
				oldest, oldestE = k2, e2
			}
		}
		if oldestE == nil {
			break
		}
		c.bytes -= oldestE.size
		delete(c.entries, oldest)
	}
}

func (c *Cache) expire() {
	cutoff := c.now().Add(-c.ttl)
	for k, e := range c.entries {
		if e.used.Before(cutoff) {
			c.bytes -= e.size
			delete(c.entries, k)
		}
	}
}
