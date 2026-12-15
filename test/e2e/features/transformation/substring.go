//go:build e2e

package transformation

import (
	"net/http"

	"github.com/kgateway-dev/kgateway/v2/pkg/utils/requestutils/curl"
	testmatchers "github.com/kgateway-dev/kgateway/v2/test/gomega/matchers"
)

func (s *testingSuite) TestSubstringCharacterOffsets() {
	s.assertPodsRunning()

	for _, tc := range []struct {
		name       string
		input      string
		suffix     string
		characters string
		third      string
	}{
		{name: "ascii", input: "abcdef", suffix: "bcdef", characters: "bc", third: "c"},
		// Includes two-, three-, and four-byte characters; byte offset 1 splits é.
		{name: "utf8", input: "é€🦀-hello", suffix: "€🦀-hello", characters: "€🦀", third: "🦀"},
		// Byte offset 2 is valid but selects "a" instead of the third character "b".
		{name: "byte-boundary", input: "éabc", suffix: "abc", characters: "ab", third: "b"},
		{name: "mixed", input: "abé€🦀z", suffix: "bé€🦀z", characters: "bé", third: "é"},
		{name: "ascii-prefix", input: "abcdefé", suffix: "bcdefé", characters: "bc", third: "c"},
	} {
		headers := map[string]any{
			"x-substring-suffix":     tc.suffix,
			"x-substring-characters": tc.characters,
			"x-substring-third":      tc.third,
		}
		s.runTestCases([]transformationTestCase{{
			name:      tc.name,
			routeName: "custom-functions",
			opts: []curl.Option{
				curl.WithPostBody(`{"foo":"bar"}`),
				curl.WithHeader("x-substring-input", tc.input),
			},
			resp: &testmatchers.HttpResponse{StatusCode: http.StatusOK, Headers: headers},
			req:  &testmatchers.HttpRequest{Headers: headers},
		}})
	}
}
