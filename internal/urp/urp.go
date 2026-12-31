// Package urp translates generation requests and their replies between wire protocols.
package urp

const (
	Version   = "urp-v1"
	chat      = "chat_completion"
	responses = "responses"
	messages  = "anthropic_messages"
	gemini    = "gemini_generate_content"
)

// Supported reports codec availability, not whether a particular payload can be represented.
func Supported(source, target string) bool {
	generation := func(op string) bool { return op == chat || op == responses || op == messages || op == gemini }
	return generation(source) && generation(target)
}

type Options struct {
	Source, Target       string
	Model, UpstreamModel string
	Provider             string
	Stream, IncludeUsage bool
}

type Loss struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type Unsupported Loss

func (u *Unsupported) Error() string { return "unsupported_conversion: " + u.Path + ": " + u.Reason }

type Event struct {
	Name string
	Data []byte
}
