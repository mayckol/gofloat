package nginx

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// directive is one nginx directive as written in a config file. A block, such as a location,
// counts as the directive that opens it.
type directive struct {
	Name string
	Args []string
	// Block is the header of the innermost block around the directive, like "server" or
	// "location @request_too_large". It is empty at the top level.
	Block string
}

// param returns the value of a key=value argument, like the rate in "rate=20r/s".
func (d directive) param(key string) (string, bool) {
	for _, arg := range d.Args {
		if value, ok := strings.CutPrefix(arg, key+"="); ok {
			return value, true
		}
	}
	return "", false
}

// loadDirectives returns the directives of every deploy/nginx/*.conf, without comments.
func loadDirectives(t *testing.T) []directive {
	t.Helper()
	files, err := filepath.Glob("*.conf")
	require.NoError(t, err)
	require.NotEmpty(t, files, "no *.conf file in deploy/nginx")

	var all []directive
	for _, file := range files {
		src, err := os.ReadFile(file)
		require.NoError(t, err)
		ds, err := parseDirectives(string(src))
		require.NoError(t, err, file)
		all = append(all, ds...)
	}
	return all
}

// named keeps the directives called name.
func named(ds []directive, name string) []directive {
	return slices.DeleteFunc(slices.Clone(ds), func(d directive) bool { return d.Name != name })
}

// inBlock keeps the directives whose innermost block has this header.
func inBlock(ds []directive, block string) []directive {
	return slices.DeleteFunc(slices.Clone(ds), func(d directive) bool { return d.Block != block })
}

// The characters that end a directive or open or close a block, and the ones that quote a word.
const (
	punctuation = ";{}"
	quotes      = `"'`
)

// token is a word or one of the characters ; { } met outside quotes.
type token struct {
	text    string
	isPunct bool
}

func parseDirectives(src string) ([]directive, error) {
	tokens, err := tokenize(src)
	if err != nil {
		return nil, err
	}
	p := &parser{}
	for _, tok := range tokens {
		if err := p.add(tok); err != nil {
			return nil, err
		}
	}
	if len(p.words) > 0 || len(p.blocks) > 0 {
		return nil, errors.New("the config ends inside a directive or a block")
	}
	return p.directives, nil
}

func tokenize(src string) ([]token, error) {
	var tokens []token
	rest := skipSpaceAndComments(src)
	for rest != "" {
		var tok token
		var err error
		tok, rest, err = nextToken(rest)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, tok)
		rest = skipSpaceAndComments(rest)
	}
	return tokens, nil
}

// skipSpaceAndComments drops the white space and the # comments before the next token.
func skipSpaceAndComments(s string) string {
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		if !strings.HasPrefix(s, "#") {
			return s
		}
		_, s, _ = strings.Cut(s, "\n")
	}
}

func nextToken(s string) (token, string, error) {
	first := s[0]
	if strings.IndexByte(punctuation, first) >= 0 {
		return token{text: s[:1], isPunct: true}, s[1:], nil
	}
	if strings.IndexByte(quotes, first) >= 0 {
		return quotedWord(s)
	}
	end := strings.IndexAny(s, " \t\r\n;{}")
	if end < 0 {
		end = len(s)
	}
	return token{text: s[:end]}, s[end:], nil
}

// quotedWord reads a word in single or double quotes, which may hold spaces and ; { } #.
func quotedWord(s string) (token, string, error) {
	quote := s[0]
	var word strings.Builder
	for i := 1; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s) && s[i+1] == quote:
			word.WriteByte(quote)
			i++
		case s[i] == quote:
			return token{text: word.String()}, s[i+1:], nil
		default:
			word.WriteByte(s[i])
		}
	}
	return token{}, "", fmt.Errorf("a %c string is never closed", quote)
}

// parser turns tokens into directives, keeping track of the blocks that are open.
type parser struct {
	directives []directive
	blocks     []string // headers of the open blocks, outermost first
	words      []string // the words of the directive being read
}

func (p *parser) add(tok token) error {
	if !tok.isPunct {
		p.words = append(p.words, tok.text)
		return nil
	}
	switch tok.text {
	case ";":
		return p.endDirective()
	case "{":
		return p.openBlock()
	}
	return p.closeBlock()
}

func (p *parser) endDirective() error {
	if len(p.words) == 0 {
		return errors.New("a ; with no directive before it")
	}
	p.emit()
	return nil
}

func (p *parser) openBlock() error {
	if len(p.words) == 0 {
		return errors.New("a { with no block name before it")
	}
	header := strings.Join(p.words, " ")
	p.emit()
	p.blocks = append(p.blocks, header)
	return nil
}

func (p *parser) closeBlock() error {
	if len(p.words) > 0 || len(p.blocks) == 0 {
		return errors.New("a } that closes no block")
	}
	p.blocks = p.blocks[:len(p.blocks)-1]
	return nil
}

func (p *parser) emit() {
	block := ""
	if len(p.blocks) > 0 {
		block = p.blocks[len(p.blocks)-1]
	}
	p.directives = append(p.directives, directive{Name: p.words[0], Args: p.words[1:], Block: block})
	p.words = nil
}

func TestParseDirectivesReadsCommentsQuotesAndBlocksAsNginxDoes(t *testing.T) {
	src := `
# a comment with ; and { and a " quote
worker on;  # a trailing comment
server {
    location ~ ^/(a|b)$ {
        return 403 '{"a":"x # y; {z}"}';
        types {}
    }
    deny all;
}
`

	got, err := parseDirectives(src)

	require.NoError(t, err)
	want := []directive{
		{Name: "worker", Args: []string{"on"}},
		{Name: "server", Args: []string{}},
		{Name: "location", Args: []string{"~", "^/(a|b)$"}, Block: "server"},
		{Name: "return", Args: []string{"403", `{"a":"x # y; {z}"}`}, Block: "location ~ ^/(a|b)$"},
		{Name: "types", Args: []string{}, Block: "location ~ ^/(a|b)$"},
		{Name: "deny", Args: []string{"all"}, Block: "server"},
	}
	assert.Equal(t, want, got)
}
