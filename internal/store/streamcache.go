package store

import (
	"container/list"
	"errors"
	"io/fs"
	"os"
	"sync"
)

// The cache holds the parsed stream files. A wait reads the length of its
// stream each poll, and a read with a cursor loads the stream: without the
// cache, each of them reads and parses the whole file.
//
// An entry is valid while the file has the same stat (size, time and inode).
// So a change from another process shows at the next read, and a write of
// this process shows too, because it changes the size or the inode.
const (
	streamCacheEntries = 64
	streamCacheBytes   = 64 << 20
)

type cacheEntry struct {
	stream string
	id     fileID
	file   *streamFile
	cost   int64
}

// streamCache is a small LRU of parsed stream files. It is safe for
// concurrent use.
type streamCache struct {
	mu    sync.Mutex
	items map[string]*list.Element
	order *list.List // the front is the most recent
	bytes int64
}

func newStreamCache() *streamCache {
	return &streamCache{items: map[string]*list.Element{}, order: list.New()}
}

// get gives the cached file of the stream when its stat is id.
func (c *streamCache) get(stream string, id fileID) *streamFile {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.items[stream]
	if el == nil {
		return nil
	}
	e := el.Value.(*cacheEntry)
	if e.id != id {
		c.removeLocked(el)
		return nil
	}
	c.order.MoveToFront(el)
	return e.file
}

// put keeps the file of the stream. A file that is more than the limit is
// not kept.
func (c *streamCache) put(stream string, id fileID, f *streamFile) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.items[stream]; el != nil {
		c.removeLocked(el)
	}
	cost := f.size + int64(len(f.lines))*48
	if cost > streamCacheBytes {
		return
	}
	c.items[stream] = c.order.PushFront(&cacheEntry{stream: stream, id: id, file: f, cost: cost})
	c.bytes += cost
	for c.order.Len() > streamCacheEntries || c.bytes > streamCacheBytes {
		c.removeLocked(c.order.Back())
	}
}

// drop forgets the stream.
func (c *streamCache) drop(stream string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.items[stream]; el != nil {
		c.removeLocked(el)
	}
}

func (c *streamCache) removeLocked(el *list.Element) {
	e := c.order.Remove(el).(*cacheEntry)
	delete(c.items, e.stream)
	c.bytes -= e.cost
}

// copyOf gives a struct that the caller can change. The slices are shared:
// no caller changes a line, and a cut back only makes a slice shorter.
func (f *streamFile) copyOf() *streamFile {
	c := *f
	return &c
}

// readStream gives the parsed stream file, from the cache when the stat of
// the file is the same. The stat comes before the read, so a write during
// the read gives an entry that the next stat does not match.
func (s *Store) readStream(stream string) (*streamFile, error) {
	path := s.streamPath(stream)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		s.cache.drop(stream)
		return &streamFile{}, nil
	}
	if err != nil {
		return nil, err
	}
	id := idOf(info)
	if f := s.cache.get(stream, id); f != nil {
		return f.copyOf(), nil
	}
	if streamFileReads != nil {
		streamFileReads()
	}
	f, err := readStreamFile(path)
	if err != nil {
		s.cache.drop(stream)
		return nil, err
	}
	s.cache.put(stream, id, f.copyOf())
	return f, nil
}

// streamFileReads is a hook for the tests: it runs at each read of a
// stream file from the disk.
var streamFileReads func()
