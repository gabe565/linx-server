package torrent

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPieceCacheEviction(t *testing.T) {
	c := newPieceCache()
	p := Pieces{Hashes: strings.Repeat("x", maxCacheSize/4)}
	for i := range 10 {
		c.store(strconv.Itoa(i), p)
	}

	assert.Len(t, c.entries, 3)
	assert.LessOrEqual(t, c.size, maxCacheSize)
	_, ok := c.load("9")
	assert.True(t, ok, "newest entry should be cached")
}

func TestPieceCacheSizeMismatch(t *testing.T) {
	c := newPieceCache()
	p, err := c.Get(t.Context(), "key", 100, strings.NewReader("short"))
	require.NoError(t, err)
	assert.Equal(t, int64(5), p.Length)
	assert.Empty(t, c.entries)
}
