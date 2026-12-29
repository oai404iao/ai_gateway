package body

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/oai404iao/ai_gateway/internal/policy"
)

var (
	ErrFileTooLarge   = fmt.Errorf("%w: file", ErrTooLarge)
	ErrFieldTooLarge  = fmt.Errorf("%w: text", ErrTooLarge)
	ErrEncoding       = fmt.Errorf("%w: encoding", ErrUnsupported)
	ErrTooManyFields  = errors.New("too many fields")
	ErrLongName       = errors.New("field name too long")
	ErrLongFilename   = errors.New("filename too long")
	ErrFileField      = errors.New("unexpected file field")
	ErrTooManyImages  = errors.New("too many images")
	ErrTooManyMasks   = errors.New("too many masks")
	ErrMissingImage   = errors.New("missing image")
	ErrDuplicateModel = errors.New("duplicate model")
	ErrModeration     = errors.New("unsupported moderation value")
	ErrStorage        = errors.New("image spool unavailable")
	ErrInvalid        = errors.New("invalid image edit multipart request")
	ErrTooLarge       = errors.New("image edit request exceeds limit")
	ErrUnsupported    = errors.New("unsupported image edit content type or encoding")
)

const (
	maxHeader   = 16 << 10
	maxPreamble = 8 << 10
	maxPadding  = 1024
)

type Multipart struct {
	Model                 string
	contentType, boundary string
	size                  int64
	pieces                []piece
	filtered              bool
	mu                    sync.Mutex
	data                  io.ReaderAt
	file                  *spoolFile
	dir                   string
	spool                 *Spool
}

type piece struct {
	start, end  int64
	modelHeader string
	user        bool
}

func (s *Spool) Edit(r *http.Request, dir string, memory, total, file int64) (*Multipart, error) {
	if r.Body == nil || memory < 0 || total <= 0 || file <= 0 {
		return nil, ErrInvalid
	}
	for _, v := range r.Header.Values("Content-Encoding") {
		for coding := range strings.SplitSeq(v, ",") {
			if !strings.EqualFold(strings.TrimSpace(coding), "identity") {
				return nil, ErrEncoding
			}
		}
	}
	if len(r.Header.Values("Content-Type")) != 1 {
		return nil, ErrUnsupported
	}
	contentType := r.Header.Get("Content-Type")
	typ, params, err := mime.ParseMediaType(contentType)
	boundary := params["boundary"]
	if err != nil || typ != "multipart/form-data" || strings.Contains(strings.ToLower(contentType), "boundary*") || multipart.NewWriter(io.Discard).SetBoundary(boundary) != nil {
		return nil, ErrUnsupported
	}
	if r.ContentLength > total {
		return nil, ErrTooLarge
	}
	m := &Multipart{contentType: contentType, boundary: boundary, spool: s, dir: dir}
	if err = m.capture(r.Body, min(memory, total), total); err == nil {
		err = m.inspect(file)
	}
	if err != nil {
		m.Close()
		return nil, err
	}
	return m, nil
}

func (m *Multipart) capture(src io.Reader, memory, total int64) error {
	var b bytes.Buffer
	var dst io.Writer = &b
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if int64(n) > total-m.size {
			return ErrTooLarge
		}
		m.size += int64(n)
		if m.file == nil && m.size > memory {
			f, e := m.spool.create(m.dir)
			if e != nil {
				return e
			}
			m.file = f
			if _, e = b.WriteTo(f); e != nil {
				return e
			}
			b = bytes.Buffer{}
			dst = m.file
		}
		if _, e := dst.Write(buf[:n]); e != nil {
			return e
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if m.file != nil {
		m.data = m.file
	} else {
		m.data = bytes.NewReader(b.Bytes())
	}
	return nil
}

func (m *Multipart) NewOutput() (EditFile, error) {
	return m.spool.create(m.dir)
}

// Buffered multipart parsers can consume a partial read and discard its error.
type EditReader struct {
	io.Reader
	StorageErr error
}

func (r *EditReader) Read(p []byte) (int, error) {
	if r.StorageErr != nil {
		return 0, r.StorageErr
	}
	n, err := r.Reader.Read(p)
	if errors.Is(err, ErrStorage) {
		r.StorageErr = err
		return 0, err
	}
	return n, err
}

type scanner struct {
	r      *bufio.Reader
	pos    int64
	marker []byte
}

// ReadSlice bounds memory even when an image contains no line breaks.
func (s *scanner) delimiter(first bool) (int64, bool, error) {
	continuation := false
	for {
		start := s.pos
		line, err := s.r.ReadSlice('\n')
		s.pos += int64(len(line))
		if !continuation && bytes.HasPrefix(line, s.marker) {
			suffix := line[len(s.marker):]
			last := bytes.HasPrefix(suffix, []byte("--"))
			if last {
				suffix = suffix[2:]
			}
			if !last || err != io.EOF {
				if err != nil || !bytes.HasSuffix(suffix, []byte("\r\n")) {
					return 0, false, ErrInvalid
				}
				suffix = suffix[:len(suffix)-2]
			}
			if len(suffix) > maxPadding || len(bytes.Trim(suffix, " \t")) != 0 {
				return 0, false, ErrInvalid
			}
			return start, last, nil
		}
		if first && s.pos > maxPreamble {
			return 0, false, ErrInvalid
		}
		continuation = err == bufio.ErrBufferFull
		if err != nil && !continuation {
			return 0, false, ErrInvalid
		}
	}
}

func (s *scanner) headers() (textproto.MIMEHeader, error) {
	var raw bytes.Buffer
	for {
		line, err := s.r.ReadSlice('\n')
		s.pos += int64(len(line))
		if err != nil || len(line)+raw.Len() > maxHeader || !bytes.HasSuffix(line, []byte("\r\n")) {
			return nil, ErrInvalid
		}
		if len(line) > 2 {
			key, _, ok := bytes.Cut(line, []byte(":"))
			if !ok || len(key) == 0 || bytes.ContainsAny(key, " \t") {
				return nil, ErrInvalid
			}
		}
		raw.Write(line)
		if len(line) == 2 {
			break
		}
	}
	h, err := textproto.NewReader(bufio.NewReader(&raw)).ReadMIMEHeader()
	if err != nil || len(h.Values("Content-Disposition")) != 1 || h["Content-Transfer-Encoding"] != nil || h["Content-Encoding"] != nil {
		return nil, ErrInvalid
	}
	return h, nil
}

func validModel(v string) bool {
	return utf8.ValidString(v) && strings.TrimSpace(v) != "" && !strings.ContainsAny(v, "\r\n\x00") && utf8.RuneCountInString(v) <= 300
}

func (m *Multipart) inspect(fileLimit int64) error {
	src := &EditReader{Reader: io.NewSectionReader(m.data, 0, m.size)}
	err := m.inspectParts(src, fileLimit)
	if src.StorageErr != nil {
		return src.StorageErr
	}
	return err
}

func (m *Multipart) inspectParts(src io.Reader, fileLimit int64) error {
	s := scanner{r: bufio.NewReaderSize(src, maxHeader), marker: []byte("--" + m.boundary)}
	start, last, err := s.delimiter(true)
	if err != nil {
		return err
	}
	images, masks := 0, 0
	var textBytes int64
	for count := 0; !last; count++ {
		if count >= 64 {
			return ErrTooManyFields
		}
		h, err := s.headers()
		if err != nil {
			return err
		}
		raw := h.Get("Content-Disposition")
		if strings.Contains(strings.ToLower(raw), "name*") {
			return ErrInvalid
		}
		disposition, p, err := mime.ParseMediaType(raw)
		name := p["name"]
		_, filename := p["filename"]
		if err != nil || disposition != "form-data" || name == "" || strings.ContainsAny(name+p["filename"], "\r\n\x00") {
			return ErrInvalid
		}
		if len(name) > 128 {
			return ErrLongName
		}
		if len(p["filename"]) > 255 {
			return ErrLongFilename
		}
		offset := s.pos
		end, final, err := s.delimiter(false)
		if err != nil {
			return err
		}
		if end-offset < 2 {
			return ErrInvalid
		}
		var tail [2]byte
		if _, err = m.data.ReadAt(tail[:], end-2); err != nil {
			return err
		}
		if string(tail[:]) != "\r\n" {
			return ErrInvalid
		}
		n := end - offset - 2
		keep := policy.Allowed("images_edit", name)
		part := piece{start: start, end: end, user: name == "user"}
		switch {
		case name == "image" || name == "image[]" || name == "mask" || filename:
			if n > fileLimit {
				return ErrFileTooLarge
			}
			switch name {
			case "image", "image[]":
				images++
			case "mask":
				masks++
			default:
				if name == "moderation" {
					return ErrModeration
				}
				if keep {
					return ErrFileField
				}
			}
			if images > 16 {
				return ErrTooManyImages
			}
			if masks > 1 {
				return ErrTooManyMasks
			}
		default:
			textBytes += n
			if n > 64<<10 || textBytes > 1<<20 {
				return ErrFieldTooLarge
			}
			if name == "model" || name == "stream" || name == "moderation" {
				data := make([]byte, n)
				if _, err = m.data.ReadAt(data, offset); err != nil {
					return err
				}
				value := string(data)
				switch name {
				case "model":
					if m.Model != "" {
						return ErrDuplicateModel
					}
					if strings.TrimSpace(value) == "" {
						return policy.ErrEmptyModel
					}
					if utf8.RuneCountInString(value) > 300 {
						return policy.ErrLongModel
					}
					if !validModel(value) {
						return policy.ErrModel
					}
					m.Model = value
					for _, key := range []string{"Content-Length", "Content-Md5", "Digest", "Content-Digest", "Repr-Digest", "Etag", "Last-Modified"} {
						h.Del(key)
					}
					var b strings.Builder
					b.WriteString("--" + m.boundary + "\r\n")
					if err = http.Header(h).Write(&b); err != nil {
						return err
					}
					part.modelHeader = b.String() + "\r\n"
				case "stream":
					v := strings.TrimSpace(value)
					if strings.EqualFold(v, "true") || v == "1" {
						return policy.ErrImageStream
					}
					if !strings.EqualFold(v, "false") && v != "0" {
						return ErrInvalid
					}
				case "moderation":
					if value != "auto" {
						return ErrModeration
					}
				}
			}
		}
		if keep {
			m.pieces = append(m.pieces, part)
		} else {
			m.filtered = true
		}
		start, last = end, final
	}
	if images == 0 {
		return ErrMissingImage
	}
	if m.Model == "" {
		return policy.ErrModel
	}
	return nil
}

type replay struct {
	io.Reader
	io.Closer
}

func (m *Multipart) Open(model string) (io.ReadCloser, string, error) {
	return m.OpenForChannel(model, false)
}

func (m *Multipart) OpenForChannel(model string, filterClientMetadata bool) (io.ReadCloser, string, error) {
	if !validModel(model) {
		return nil, "", ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.data == nil {
		return nil, "", os.ErrClosed
	}
	data := m.data
	var closer io.Closer
	if m.file != nil {
		f, err := m.file.duplicate()
		if err != nil {
			return nil, "", err
		}
		data = f
		closer = f
	}
	var src io.Reader = io.NewSectionReader(data, 0, m.size)
	if m.filtered || model != m.Model || filterClientMetadata {
		parts := make([]io.Reader, 0, len(m.pieces)+1)
		for _, p := range m.pieces {
			if filterClientMetadata && p.user {
				continue
			}
			if p.modelHeader != "" {
				parts = append(parts, strings.NewReader(p.modelHeader+model+"\r\n"))
			} else {
				parts = append(parts, io.NewSectionReader(data, p.start, p.end-p.start))
			}
		}
		parts = append(parts, strings.NewReader("--"+m.boundary+"--\r\n"))
		src = io.MultiReader(parts...)
	}
	if closer == nil {
		return io.NopCloser(src), m.contentType, nil
	}
	return replay{src, closer}, m.contentType, nil
}

func (m *Multipart) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data = nil
	if m.file == nil {
		return nil
	}
	err := m.file.Close()
	m.file = nil
	return err
}
