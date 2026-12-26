package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gabe565.com/linx-server/internal/backends"
	"gabe565.com/linx-server/internal/config"
	"gabe565.com/linx-server/internal/headers"
	"gabe565.com/linx-server/internal/template"
	"gabe565.com/linx-server/internal/util"
)

type DisplayJSON struct {
	OriginalName     string   `json:"original_name,omitzero"`
	Filename         string   `json:"filename"`
	DirectURL        string   `json:"direct_url"`
	DownloadURL      string   `json:"download_url"`
	TorrentURL       string   `json:"torrent_url,omitzero"`
	Expiry           string   `json:"expiry"`
	Size             string   `json:"size"`
	Mimetype         string   `json:"mimetype"`
	Language         string   `json:"language,omitzero"`
	ArchiveFiles     []string `json:"archive_files,omitzero"`
	ArchiveTruncated bool     `json:"archive_truncated,omitzero"`
	BurnAfterRead    bool     `json:"burn_after_read,omitzero"`
}

func FileDisplay(w http.ResponseWriter, r *http.Request, fileName string, metadata backends.Metadata) {
	if strings.EqualFold("application/json", r.Header.Get("Accept")) {
		directURL := headers.GetSelifURL(r, fileName)
		downloadURL := *directURL
		q := downloadURL.Query()
		q.Set("download", "")
		downloadURL.RawQuery = q.Encode()

		var signed bool
		if !isStreamed(metadata.Mimetype) {
			var signedURL *url.URL
			if signedURL, signed = presignedURL(r.Context(), fileName, metadata, ""); signed {
				directURL = signedURL
			}
		}

		res := DisplayJSON{
			OriginalName:     metadata.OriginalName,
			Filename:         fileName,
			DirectURL:        directURL.String(),
			DownloadURL:      downloadURL.String(),
			Expiry:           strconv.FormatInt(max(metadata.Expiry.Unix(), 0), 10),
			Size:             strconv.FormatInt(metadata.Size, 10),
			Mimetype:         metadata.Mimetype,
			Language:         util.InferLang(fileName, metadata),
			ArchiveFiles:     metadata.ArchiveFiles,
			ArchiveTruncated: metadata.ArchiveTruncated,
			BurnAfterRead:    metadata.BurnAfterRead,
		}

		if metadata.BurnAfterRead {
			// The listing would leak the contents
			res.ArchiveFiles = nil
			res.ArchiveTruncated = false
		} else if !config.Default.NoTorrent {
			res.TorrentURL = headers.GetTorrentURL(r, fileName).String()
		}

		switch {
		case metadata.BurnAfterRead:
			w.Header().Set("Cache-Control", "no-store")
		case metadata.AccessKey != "" || config.Default.RemoteAuthFile() != "":
			w.Header().Set("Cache-Control", "private, no-cache")
		default:
			w.Header().Set("Cache-Control", "public, no-cache")
		}
		w.Header().Set("Vary", "Accept, Linx-Delete-Key")
		w.Header().Set("Content-Type", "application/json")

		modTime := metadata.ModTime
		switch {
		case signed:
			// A cached response would contain an expired URL
			w.Header().Set("Cache-Control", "no-store")
			modTime = time.Time{}
		case !metadata.BurnAfterRead:
			// The checksum could be used to guess the contents of a burn-after-read file
			w.Header().Set("ETag", metadata.Etag())
		}

		b, _ := json.Marshal(res)
		http.ServeContent(w, r, fileName, modTime, bytes.NewReader(b))
		return
	}

	description := "Download this file on " + config.Default.SiteName + "."
	if !metadata.Expiry.IsZero() {
		description += " Expires " + metadata.Expiry.Format("Jan 2, 2006") + "."
	}
	if metadata.BurnAfterRead {
		description += " This file will be deleted after it is viewed."
	}

	prettyName := metadata.OriginalName
	if metadata.OriginalName == "" {
		prettyName = fileName
	}

	AssetHandler(
		template.WithTitle(prettyName),
		template.WithDescription(description),
	)(w, r)
}

// isStreamed reports whether browsers load a file in parts as it's viewed.
// A signed URL could expire before the last part is loaded.
func isStreamed(mimetype string) bool {
	return strings.HasPrefix(mimetype, "audio/") ||
		strings.HasPrefix(mimetype, "video/") ||
		mimetype == "application/pdf"
}

// presignedURL returns a URL that fetches the file directly from storage, if supported.
func presignedURL(
	ctx context.Context, fileName string, metadata backends.Metadata, disposition string,
) (*url.URL, bool) {
	if !config.Default.S3.PresignedURLs || metadata.BurnAfterRead {
		return nil, false
	}
	backend, ok := config.StorageBackend.(backends.PresignedBackend)
	if !ok {
		return nil, false
	}
	u, err := backend.GetPresignedURL(ctx, fileName, disposition)
	if err != nil {
		if !errors.Is(err, backends.ErrPresignedUnsupported) {
			slog.Error("Failed to sign URL", "path", fileName, "error", err)
		}
		return nil, false
	}
	return u, true
}
