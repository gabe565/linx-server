package torrent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"

	"gabe565.com/utils/bytefmt"
)

const (
	maxConcurrentHashes = 2
	maxCacheSize        = 16 * bytefmt.MiB
	cacheEntryOverhead  = 256
)

type Pieces struct {
	Hashes string
	Length int64
}

// HashPieces hashes each piece of a file, stopping early if ctx is canceled.
func HashPieces(ctx context.Context, f io.Reader) (Pieces, error) {
	var hashes bytes.Buffer
	var length int64
	chunk := make([]byte, PieceLength)
	for {
		if err := ctx.Err(); err != nil {
			return Pieces{}, err
		}

		n, err := io.ReadFull(f, chunk)
		if n != 0 {
			length += int64(n)
			hashes.Write(HashPiece(chunk[:n]))
		}
		switch {
		case err == nil:
		case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
			return Pieces{Hashes: hashes.String(), Length: length}, nil
		default:
			return Pieces{}, err
		}
	}
}

// pieceCache keeps piece hashes in memory and limits concurrent hashing.
type pieceCache struct {
	slots   chan struct{}
	mu      sync.Mutex
	entries map[string]Pieces
	size    int
}

func newPieceCache() *pieceCache {
	return &pieceCache{
		slots:   make(chan struct{}, maxConcurrentHashes),
		entries: make(map[string]Pieces),
	}
}

// Get returns the cached pieces for key, or hashes f. The result is only
// cached when its length matches size.
func (c *pieceCache) Get(ctx context.Context, key string, size int64, f io.Reader) (Pieces, error) {
	if p, ok := c.load(key); ok {
		return p, nil
	}

	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return Pieces{}, ctx.Err()
	}

	// Another request may have finished while this one waited
	if p, ok := c.load(key); ok {
		return p, nil
	}

	p, err := HashPieces(ctx, f)
	if err == nil && p.Length == size {
		c.store(key, p)
	}
	return p, err
}

func (c *pieceCache) load(key string) (Pieces, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.entries[key]
	return p, ok
}

func (c *pieceCache) store(key string, p Pieces) {
	c.mu.Lock()
	defer c.mu.Unlock()

	cost := entryCost(key, p)
	if _, ok := c.entries[key]; ok || cost > maxCacheSize {
		return
	}
	// Map order is random, so this evicts random entries
	for k, v := range c.entries {
		if c.size+cost <= maxCacheSize {
			break
		}
		delete(c.entries, k)
		c.size -= entryCost(k, v)
	}
	c.entries[key] = p
	c.size += cost
}

func entryCost(key string, p Pieces) int {
	return len(key) + len(p.Hashes) + cacheEntryOverhead
}
