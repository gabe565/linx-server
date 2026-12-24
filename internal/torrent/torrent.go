package torrent

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec
	"errors"
	"log/slog"
	"net/http"
	"time"

	"gabe565.com/linx-server/internal/backends"
	"gabe565.com/linx-server/internal/config"
	"gabe565.com/linx-server/internal/handlers"
	"gabe565.com/linx-server/internal/headers"
	"gabe565.com/linx-server/internal/util"
	"gabe565.com/utils/bytefmt"
	"github.com/go-chi/chi/v5"
	"github.com/zeebo/bencode"
)

const PieceLength = 256 * bytefmt.KiB

//nolint:gochecknoglobals
var cache = newPieceCache()

type Info struct {
	PieceLength int    `bencode:"piece length"`
	Pieces      string `bencode:"pieces"`
	Name        string `bencode:"name"`
	Length      int64  `bencode:"length"`
}

type Torrent struct {
	Encoding string   `bencode:"encoding"`
	Info     Info     `bencode:"info"`
	URLList  []string `bencode:"url-list"`
}

func HashPiece(piece []byte) []byte {
	h := sha1.New() //nolint:gosec
	h.Write(piece)
	return h.Sum(nil)
}

// CreateTorrent encodes a torrent that shows displayName and downloads fileName.
func CreateTorrent(fileName, displayName string, pieces Pieces, r *http.Request) ([]byte, error) {
	url := headers.GetSelifURL(r, fileName)
	return bencode.EncodeBytes(&Torrent{
		Encoding: "UTF-8",
		Info: Info{
			PieceLength: PieceLength,
			Pieces:      pieces.Hashes,
			Name:        displayName,
			Length:      pieces.Length,
		},
		URLList: []string{url.String()},
	})
}

func FileTorrentHandler(w http.ResponseWriter, r *http.Request) {
	fileName := chi.URLParam(r, "name")

	metadata, f, err := config.StorageBackend.Get(r.Context(), fileName)
	if err != nil {
		switch {
		case errors.Is(err, backends.ErrNotFound):
			handlers.ErrorMsg(w, r, http.StatusNotFound, "File not found")
			return
		case errors.Is(err, backends.ErrBadMetadata):
			slog.Error("Corrupt metadata", "path", fileName, "error", err)
			handlers.ErrorMsg(w, r, http.StatusInternalServerError, "Corrupt metadata")
			return
		default:
			slog.Error("Failed to get file", "path", fileName, "error", err)
			handlers.Error(w, r, http.StatusInternalServerError)
			return
		}
	}
	defer func() {
		_ = f.Close()
	}()

	if metadata.BurnAfterRead {
		handlers.ErrorMsg(w, r, http.StatusNotFound, "File not found")
		return
	}

	if metadata.Expired() {
		//nolint:gosec // Intentional async cleanup; delete should not block the response.
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()

			if err := config.StorageBackend.Delete(ctx, fileName); err != nil {
				slog.Error("Failed to delete expired file", "path", fileName)
			}
		}()

		handlers.ErrorMsg(w, r, http.StatusNotFound, "File not found")
		return
	}

	if src, err := handlers.CheckAccessKey(r, &metadata); err != nil {
		// remove invalid cookie
		if src == handlers.AccessKeySourceCookie {
			handlers.SetAccessKeyCookies(w, r, fileName, "", time.Time{})
		}
		handlers.Error(w, r, http.StatusUnauthorized)
		return
	}

	pieces, err := cache.Get(r.Context(), fileName+"\n"+metadata.Etag(), metadata.Size, f)
	if err != nil {
		if r.Context().Err() == nil {
			slog.Error("Failed to hash file", "path", fileName, "error", err)
			handlers.ErrorMsg(w, r, http.StatusInternalServerError, "Could not create torrent")
		}
		return
	}

	displayName := fileName
	if metadata.OriginalName != "" {
		displayName = metadata.OriginalName
	}

	encoded, err := CreateTorrent(fileName, displayName, pieces, r)
	if err != nil {
		handlers.ErrorMsg(w, r, http.StatusInternalServerError, "Could not create torrent")
		return
	}

	w.Header().Set(`Content-Disposition`, util.EncodeContentDisposition("attachment", displayName+".torrent"))
	http.ServeContent(w, r, "", time.Now(), bytes.NewReader(encoded))
}
