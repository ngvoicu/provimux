package executor

import (
	"compress/gzip"
	"encoding/binary"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/MoeForge/moego/ojson"
	"github.com/klauspost/compress/zstd"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/hostname"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"google.golang.org/protobuf/encoding/protowire"
)

// ProvimuxSentRequest is one request an attempt handed to its transport, as Provimux's decorator saw it.
type ProvimuxSentRequest struct {
	Scheme string // of the request's URL, lower case
	Host   string // its host, lower case, without the port
	Port   string // its port; "" = the scheme's default
	Model  string // the model id read from the request's body or path (answered-by.md 4.2); "" = none
	Signer string // which credential headers the request carries, by name only: "x-api-key", "authorization", "both", ""
	Status int    // the status of its response; 0 = no response arrived

	// unread: the request has a body, or a model in its URL, in a form the reader does not know, a body it cannot read
	// again (no GetBody, or larger than the reader reads), or two models that differ.
	unread bool
	// untrusted: non-ASCII hostname, URL userinfo or a conflicting Host header.
	untrusted bool
	// detached: the request was made on another context than the attempt's own. It is not known to be the attempt's:
	// it never names an entry, though it can still be the answering executor's housekeeping.
	detached bool

	entry                        readings.Ref
	facts                        readings.Facts
	blockTTLs                    []*readings.TTL
	unifiedStatus, overageStatus string
	observed                     bool

	method, path, mediaType string // for the closed housekeeping list
	empty                   bool   // the request has no body
}

// provimuxSentBodyLimit is the largest body the reader reads. A larger one is not read.
const provimuxSentBodyLimit = 64 << 20

// provimuxObserveRequest notes what req sends, without the model and the status.
func provimuxObserveRequest(req *http.Request) ProvimuxSentRequest {
	var observed ProvimuxSentRequest
	if req == nil || req.URL == nil {
		observed.unread = true
		return observed
	}
	observed.Scheme = strings.ToLower(req.URL.Scheme)
	observed.Host = hostname.LowerASCII(req.URL.Hostname())
	observed.Port = req.URL.Port()
	if (observed.Scheme == "https" && observed.Port == "443") || (observed.Scheme == "http" && observed.Port == "80") {
		observed.Port = ""
	}
	observed.Signer = provimuxSigner(req.Header)
	observed.method, observed.path = req.Method, req.URL.Path
	observed.mediaType, _, _ = mime.ParseMediaType(req.Header.Get("Content-Type"))
	observed.mediaType = strings.ToLower(observed.mediaType)
	host := strings.Trim(req.Host, " \t\r\n")
	observed.untrusted = observed.Host == "" || (host != "" && !provimuxSameAuthority(host, observed))
	observed.empty = req.Body == nil || req.Body == http.NoBody
	return observed
}

// provimuxSameAuthority reports whether the Host a request is sent with is its URL's host and port.
func provimuxSameAuthority(host string, observed ProvimuxSentRequest) bool {
	name, port := host, ""
	if h, p, err := net.SplitHostPort(host); err == nil {
		name, port = h, p
	}
	if (observed.Scheme == "https" && port == "443") || (observed.Scheme == "http" && port == "80") {
		port = ""
	}
	return hostname.LowerASCII(strings.TrimSuffix(name, ".")) == observed.Host && port == observed.Port
}

// provimuxSigner names the credential headers of a request: x-api-key, Authorization, both or neither. The names are
// compared without regard to case, as a vendor reads them.
func provimuxSigner(header http.Header) string {
	var apiKey, authorization bool
	for name, values := range header {
		if len(values) == 0 {
			continue
		}
		switch {
		case strings.EqualFold(name, "x-api-key"):
			apiKey = true
		case strings.EqualFold(name, "authorization"):
			authorization = true
		}
	}
	switch {
	case apiKey && authorization:
		return "both"
	case apiKey:
		return "x-api-key"
	case authorization:
		return "authorization"
	}
	return ""
}

// ProvimuxPreparedModel uses the same model reader as the answering attempt's
// sent statement, while the prepared request can still be inspected locally.
func ProvimuxPreparedModel(req *http.Request) (string, bool) {
	observed := provimuxObserveRequest(req)
	if observed.unread || observed.untrusted || observed.empty {
		return "", false
	}
	model, unread := provimuxModelOf(req, observed.mediaType)
	return model, model != "" && !unread
}

// provimuxModelOf reads the model of req, sent with mediaType: the <id> of a URL path .../models/<id>:<method>; from
// its body as GetBody gives it again (zstd or gzip decoded where Content-Encoding says so): the top-level "model" of a JSON
// body (or of a form), field 21 of a Connect message to Devin's chat method. unread is true where the body cannot be
// read again, where a body or a model is in a form the reader does not know, and where two models differ.
func provimuxModelOf(req *http.Request, mediaType string) (model string, unread bool) {
	model, _, unread = provimuxModelAndBodyOf(req, mediaType)
	return
}

func provimuxModelAndBodyOf(req *http.Request, mediaType string) (model, body string, unread bool) {
	pathModel, pathUnread := provimuxPathModel(req.URL)
	if pathUnread {
		return "", "", true
	}
	body, readable := provimuxBodyOf(req)
	if readable {
		body, readable = provimuxDecode(body, provimuxEncodings(req.Header))
	}
	if !readable {
		return "", "", true
	}
	bodyModel, bodyUnread := provimuxBodyModel(req.URL.Path, mediaType, body)
	switch {
	case bodyUnread, !utf8.ValidString(bodyModel):
		return "", "", true
	case pathModel != "" && bodyModel != "" && pathModel != bodyModel:
		return "", "", true
	case pathModel != "":
		return pathModel, body, false
	}
	return bodyModel, body, false
}

// provimuxBodyOf reads req's body again, from GetBody, as a string that lives only while the model is read: "" for a
// request without a body. ok is false without GetBody, for a body larger than the reader reads, and where it cannot be
// read.
func provimuxBodyOf(req *http.Request) (body string, ok bool) {
	if req.Body == nil || req.Body == http.NoBody {
		return "", true
	}
	if req.GetBody == nil || req.ContentLength > provimuxSentBodyLimit {
		return "", false
	}
	reader, err := req.GetBody()
	if err != nil {
		return "", false
	}
	defer func() { _ = reader.Close() }()
	var text strings.Builder
	if req.ContentLength > 0 {
		text.Grow(int(req.ContentLength))
	}
	n, err := io.Copy(&text, io.LimitReader(reader, provimuxSentBodyLimit+1))
	if err != nil || n > provimuxSentBodyLimit {
		return "", false
	}
	return text.String(), true
}

// provimuxPathModel reads the <id> of a path .../models/<id>:<method> (Gemini, Vertex's native route). A path whose
// models are a publisher's other than Google's (.../publishers/<p>/models/<id>:<method>) is not read: the id alone
// would not name the model.
func provimuxPathModel(u *url.URL) (model string, unread bool) {
	if u == nil {
		return "", false
	}
	path := u.Path
	i := strings.LastIndex(path, "/models/")
	if i < 0 {
		return "", false
	}
	rest := path[i+len("/models/"):]
	colon := strings.IndexByte(rest, ':')
	if colon < 0 {
		return "", false
	}
	id, method := rest[:colon], rest[colon+1:]
	if method == "" || strings.Contains(method, "/") {
		return "", false
	}
	if id == "" || strings.Contains(id, "/") || !utf8.ValidString(id) {
		return "", true
	}
	if before := path[:i]; strings.Contains(before, "/publishers/") {
		publisher := before[strings.LastIndex(before, "/publishers/")+len("/publishers/"):]
		if publisher != "google" {
			return "", true
		}
	}
	return strings.Clone(id), false
}

// provimuxBodyModel reads the model of a body sent to path with mediaType.
func provimuxBodyModel(path, mediaType, body string) (model string, unread bool) {
	if strings.TrimSpace(body) == "" {
		return "", false
	}
	switch {
	case mediaType == "application/connect+proto":
		return provimuxConnectModel(path, []byte(body))
	case mediaType == "application/x-www-form-urlencoded":
		return provimuxFormModel(body)
	case strings.Contains(mediaType, "json") || (mediaType == "" && strings.HasPrefix(strings.TrimSpace(body), "{")):
		return provimuxJSONModel(body)
	}
	return "", true
}

// provimuxEncodings lists a request's content encodings, in order, without identity.
func provimuxEncodings(header http.Header) []string {
	var encodings []string
	for _, value := range header.Values("Content-Encoding") {
		for _, encoding := range strings.Split(value, ",") {
			if encoding = strings.ToLower(strings.TrimSpace(encoding)); encoding != "" && encoding != "identity" {
				encodings = append(encodings, encoding)
			}
		}
	}
	return encodings
}

// provimuxDecode decodes body for its encodings: none, zstd alone (Codex's request compression) or gzip alone
// (Claude's), each to at most provimuxSentBodyLimit bytes. Any other is not read, and neither is a body that does not
// decode whole or decodes to more.
func provimuxDecode(body string, encodings []string) (string, bool) {
	switch {
	case len(encodings) == 0:
		return body, true
	case len(encodings) == 1 && encodings[0] == "zstd":
		decoder, errDecoder := zstd.NewReader(nil, zstd.WithDecoderMaxMemory(provimuxSentBodyLimit))
		if errDecoder != nil {
			return "", false
		}
		defer decoder.Close()
		decoded, errDecode := decoder.DecodeAll([]byte(body), nil)
		if errDecode != nil {
			return "", false
		}
		return string(decoded), true
	case len(encodings) == 1 && encodings[0] == "gzip":
		reader, errReader := gzip.NewReader(strings.NewReader(body))
		if errReader != nil {
			return "", false
		}
		defer func() { _ = reader.Close() }()
		var decoded strings.Builder
		n, errDecode := io.Copy(&decoded, io.LimitReader(reader, provimuxSentBodyLimit+1))
		if errDecode != nil || n > provimuxSentBodyLimit {
			return "", false
		}
		return decoded.String(), true
	}
	return "", false
}

// provimuxJSONModel reads the top-level "model" of a JSON object: a string, once. A body that is not an object, a
// "model" that is not a non-empty string, and two "model" keys are not read.
func provimuxJSONModel(body string) (model string, unread bool) {
	if !ojson.Valid(body) {
		return "", true
	}
	root := ojson.Parse(body)
	if !root.IsObject() {
		return "", true
	}
	seen := false
	root.ForEach(func(key, value ojson.Result) bool {
		if key.String() != "model" {
			return true
		}
		if seen || value.Type != ojson.String || value.String() == "" {
			unread = true
			return false
		}
		seen, model = true, strings.Clone(value.String()) // a string of its own: the body is let go after this
		return true
	})
	if unread {
		return "", true
	}
	return model, false
}

// provimuxFormModel reads the "model" of a form: once, or the same each time.
func provimuxFormModel(body string) (model string, unread bool) {
	values, errParse := url.ParseQuery(body)
	if errParse != nil {
		return "", true
	}
	models := values["model"]
	if len(models) == 0 {
		return "", false
	}
	for _, value := range models {
		if value == "" || value != models[0] {
			return "", true
		}
	}
	return strings.Clone(models[0]), false // a string of its own: the body is let go after this
}

// provimuxDevinChatMethod is the path of Devin's chat method (helps.DevinChatPath), whose message carries the model
// in field 21 (helps.BuildDevinGetChatMessageRequest).
const provimuxDevinChatMethod = "/exa.api_server_pb.ApiServerService/GetChatMessage"

// provimuxConnectModel reads field 21 of the one uncompressed Connect frame of a request to Devin's chat method. Any
// other method carries no model; a chat request in another shape is not read.
func provimuxConnectModel(path string, body []byte) (model string, unread bool) {
	if !strings.HasSuffix(path, provimuxDevinChatMethod) {
		return "", false
	}
	if len(body) < 5 || body[0] != 0 || int(binary.BigEndian.Uint32(body[1:5])) != len(body)-5 {
		return "", true
	}
	message := body[5:]
	seen := false
	for len(message) > 0 {
		number, kind, n := protowire.ConsumeTag(message)
		if n < 0 {
			return "", true
		}
		message = message[n:]
		if number == 21 {
			if kind != protowire.BytesType {
				return "", true
			}
			value, m := protowire.ConsumeBytes(message)
			if m < 0 || len(value) == 0 || !utf8.Valid(value) || (seen && string(value) != model) {
				return "", true
			}
			seen, model = true, string(value)
			message = message[m:]
			continue
		}
		m := protowire.ConsumeFieldValue(number, kind, message)
		if m < 0 {
			return "", true
		}
		message = message[m:]
	}
	if !seen {
		return "", true
	}
	return model, false
}
