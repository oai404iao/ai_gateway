package sessionheader

import (
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/provider/general"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

const (
	keyID     = "00112233-4455-6677-8899-aabbccddeeff"
	channelID = "ffeeddcc-bbaa-9988-7766-554433221100"
)

func TestSessionHeaderVectors(t *testing.T) {
	var digest [32]byte
	for i := range digest {
		digest[i] = byte(i)
	}
	for _, tc := range []struct {
		scope Scope
		want  string
	}{
		{Scope{KeyID: keyID, Digest: digest, Window: 1}, "0866a832-bc58-86a8-bdd2-390f1c898061"},
		{Scope{KeyID: keyID, Window: Window(time.Unix(604799, 999999999))}, "3e965ebd-b357-80b0-b2d9-6d3d3196bd5c"},
		{Scope{KeyID: keyID, Window: Window(time.Unix(604800, 0))}, "774280dc-50da-883f-95ce-aac946596223"},
		{Scope{ProbeID: keyID}, "2922f51d-f7d6-8f37-b9cf-997c2f781be1"},
	} {
		if got := tc.scope.value(uuid.MustParse(channelID)); got != uuid.MustParse(tc.want) {
			t.Errorf("got %s, want %s", got, tc.want)
		}
	}
}

func TestSessionHeaderReplace(t *testing.T) {
	c := &routing.Candidate{Channel: channelID, Header: "X-Secret", Auth: "header"}
	req := &http.Request{Header: http.Header{"SESSION-ID": {"first"}, "session-id": {"second", "third"}, "X-Secret": {"credential"}}}
	scope := Scope{KeyID: keyID}
	c.UpstreamSessionHeader = "x-SECRET"
	before := req.Header.Clone()
	if err := scope.Inject(req, c, general.Provider{}); !errors.Is(err, routing.ErrInvalidConfig) || !reflect.DeepEqual(req.Header, before) {
		t.Fatal("credential conflict did not fail without mutation")
	}
	c.UpstreamSessionHeader = "sEsSiOn-ID"
	if err := scope.Inject(req, c, general.Provider{}); err != nil {
		t.Fatal(err)
	}
	want := http.Header{"Session-Id": {"3e965ebd-b357-80b0-b2d9-6d3d3196bd5c"}, "X-Secret": {"credential"}}
	if !reflect.DeepEqual(req.Header, want) {
		t.Fatal("did not replace every spelling with exactly one value")
	}
}
