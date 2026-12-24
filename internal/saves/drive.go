package saves

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	folderMIME = "application/vnd.google-apps.folder"
	fileFields = "id,name,size,modifiedTime,sha256Checksum"
	chunk      = 8 << 20 // a multiple of 256 KiB, as Drive requires
)

// ErrSignedOut means Google no longer accepts the stored sign-in.
var ErrSignedOut = errors.New("signed out of Google. Sign in again")

// File is a file on Drive.
type File struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Size     int64     `json:"size,string"`
	Modified time.Time `json:"modifiedTime"`
	SHA256   string    `json:"sha256Checksum"`
}

// Drive is a small client for the few calls needed.
type Drive struct {
	Base  string // https://www.googleapis.com
	Token func(ctx context.Context, renew bool) (string, error)
	HTTP  *http.Client
	Wait  time.Duration // first retry delay

	mu      sync.Mutex
	folders map[string]string
}

type driveError struct {
	Code   int
	Reason string
}

func (e *driveError) Error() string {
	switch {
	case e.Reason == "storageQuotaExceeded":
		return "Google Drive is full"
	case e.Code == 403:
		return "Google Drive refused access. Sign out, sign in again and tick the Drive permission"
	case e.Code == 404:
		return "the file is no longer on Google Drive"
	}
	return fmt.Sprintf("Google Drive answered with error %d", e.Code)
}

func (d *Drive) do(ctx context.Context, method, u, ctype string, body []byte, hdr map[string]string, ok ...int) (*http.Response, error) {
	renew := false
	var last error
	for try := 0; try < 5; try++ {
		if try > 0 {
			select {
			case <-time.After(d.Wait << (try - 1)):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		tok, err := d.Token(ctx, renew)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := d.HTTP.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			last = errors.New("Google Drive could not be reached")
			continue
		}
		for _, c := range append(ok, 200, 201, 204, 206) {
			if resp.StatusCode == c {
				return resp, nil
			}
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		var e struct {
			Error struct {
				Errors []struct {
					Reason string `json:"reason"`
				} `json:"errors"`
			} `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		de := &driveError{Code: resp.StatusCode}
		if len(e.Error.Errors) > 0 {
			de.Reason = e.Error.Errors[0].Reason
		}
		last = de
		switch {
		case resp.StatusCode == 401 && !renew:
			renew = true
		case resp.StatusCode == 401:
			return nil, ErrSignedOut
		case resp.StatusCode == 429 || resp.StatusCode >= 500 || strings.Contains(strings.ToLower(de.Reason), "ratelimit"):
		default:
			return nil, de
		}
	}
	return nil, last
}

func (d *Drive) json(ctx context.Context, method, path string, q url.Values, in, out any) error {
	var b []byte
	ct := ""
	if in != nil {
		b, _ = json.Marshal(in)
		ct = "application/json"
	}
	r, err := d.do(ctx, method, d.Base+path+"?"+q.Encode(), ct, b, nil)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if out == nil {
		return nil
	}
	if json.NewDecoder(r.Body).Decode(out) != nil {
		return errors.New("Google Drive sent an unreadable answer")
	}
	return nil
}

func quote(s string) string { return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'" }

func (d *Drive) list(ctx context.Context, q, order string, max int) ([]File, error) {
	var out []File
	v := url.Values{"q": {q}, "fields": {"nextPageToken,files(" + fileFields + ")"}, "pageSize": {strconv.Itoa(min(max, 100))}, "orderBy": {order}}
	for {
		var r struct {
			Next  string `json:"nextPageToken"`
			Files []File `json:"files"`
		}
		if err := d.json(ctx, "GET", "/drive/v3/files", v, nil, &r); err != nil {
			return nil, err
		}
		if out = append(out, r.Files...); r.Next == "" || len(out) >= max {
			return out, nil
		}
		v.Set("pageToken", r.Next)
	}
}

// Find returns a file by name, or nil.
func (d *Drive) Find(ctx context.Context, name, parent string) (*File, error) {
	l, err := d.list(ctx, "name="+quote(name)+" and "+quote(parent)+" in parents and trashed=false and mimeType!="+quote(folderMIME), "modifiedTime desc", 1)
	if err != nil || len(l) == 0 {
		return nil, err
	}
	return &l[0], nil
}

// List returns the files in a folder, newest name first.
func (d *Drive) List(ctx context.Context, parent string) ([]File, error) {
	return d.list(ctx, quote(parent)+" in parents and trashed=false and mimeType!="+quote(folderMIME), "name desc", 500)
}

// Folder returns a folder's ID, or "" when it does not exist and create is off.
func (d *Drive) Folder(ctx context.Context, name, parent string, create bool) (string, error) {
	key := parent + "/" + name
	d.mu.Lock()
	id := d.folders[key]
	d.mu.Unlock()
	if id != "" {
		return id, nil
	}
	l, err := d.list(ctx, "mimeType="+quote(folderMIME)+" and name="+quote(name)+" and "+quote(parent)+" in parents and trashed=false", "createdTime", 1)
	if err != nil {
		return "", err
	}
	if len(l) > 0 {
		id = l[0].ID
	} else if create {
		var f File
		if err := d.json(ctx, "POST", "/drive/v3/files", url.Values{"fields": {"id"}}, map[string]any{"name": name, "mimeType": folderMIME, "parents": []string{parent}}, &f); err != nil {
			return "", err
		}
		id = f.ID
	}
	if id != "" {
		d.mu.Lock()
		if d.folders == nil {
			d.folders = map[string]string{}
		}
		d.folders[key] = id
		d.mu.Unlock()
	}
	return id, nil
}

// Forget drops remembered folder IDs, in case one was deleted.
func (d *Drive) Forget() { d.mu.Lock(); d.folders = nil; d.mu.Unlock() }

// Upload stores size bytes from r. With id it replaces that file's content.
// Large files are sent in pieces, and a dropped connection resumes.
func (d *Drive) Upload(ctx context.Context, id, name, parent, mime string, r io.ReaderAt, size int64) (*File, error) {
	method, path, meta := "POST", "/upload/drive/v3/files", map[string]any{"name": name, "parents": []string{parent}}
	if id != "" {
		method, path, meta = "PATCH", path+"/"+id, map[string]any{}
	}
	b, _ := json.Marshal(meta)
	resp, err := d.do(ctx, method, d.Base+path+"?uploadType=resumable&fields="+fileFields, "application/json", b,
		map[string]string{"X-Upload-Content-Type": mime, "X-Upload-Content-Length": strconv.FormatInt(size, 10)})
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if loc == "" {
		return nil, errors.New("Google Drive did not accept the upload")
	}
	buf := make([]byte, chunk)
	for off := int64(0); ; {
		n := min(size-off, chunk)
		if n > 0 {
			if _, err := r.ReadAt(buf[:n], off); err != nil && !(err == io.EOF) {
				return nil, err
			}
		}
		rng := fmt.Sprintf("bytes %d-%d/%d", off, off+n-1, size)
		if size == 0 {
			rng = "bytes */0"
		}
		resp, err := d.do(ctx, "PUT", loc, mime, buf[:n], map[string]string{"Content-Range": rng}, 308)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != 308 {
			var f File
			err := json.NewDecoder(resp.Body).Decode(&f)
			resp.Body.Close()
			if err != nil || f.ID == "" {
				return nil, errors.New("Google Drive did not confirm the upload")
			}
			return &f, nil
		}
		resp.Body.Close()
		next := int64(0)
		if _, to, ok := strings.Cut(resp.Header.Get("Range"), "-"); ok {
			if v, err := strconv.ParseInt(to, 10, 64); err == nil {
				next = v + 1
			}
		}
		if next < off || next > size {
			return nil, errors.New("the upload got out of step. Try again")
		}
		off = next
	}
}

// Copy duplicates a file on Google's side, without downloading it.
func (d *Drive) Copy(ctx context.Context, id, name, parent string) error {
	return d.json(ctx, "POST", "/drive/v3/files/"+id+"/copy", url.Values{"fields": {"id"}}, map[string]any{"name": name, "parents": []string{parent}}, nil)
}

// Download streams a file.
func (d *Drive) Download(ctx context.Context, id string, w io.Writer) error {
	r, err := d.do(ctx, "GET", d.Base+"/drive/v3/files/"+id+"?alt=media", "", nil, nil)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if _, err := io.Copy(w, io.LimitReader(r.Body, maxBytes)); err != nil {
		return errors.New("the download was interrupted")
	}
	return nil
}

// Delete removes a file.
func (d *Drive) Delete(ctx context.Context, id string) error {
	return d.json(ctx, "DELETE", "/drive/v3/files/"+id, nil, nil, nil)
}

// Account returns the signed-in address.
func (d *Drive) Account(ctx context.Context) (string, error) {
	var a struct {
		User struct {
			Mail string `json:"emailAddress"`
		} `json:"user"`
	}
	err := d.json(ctx, "GET", "/drive/v3/about", url.Values{"fields": {"user(emailAddress)"}}, nil, &a)
	return a.User.Mail, err
}
