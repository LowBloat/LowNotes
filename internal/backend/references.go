package backend

import (
	"bytes"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	mdtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// reference is the destination of a Markdown link, picture or definition, or of
// a [[wikilink]], with its place in the text. Changing only these bytes keeps
// labels, titles and code examples.
type reference struct {
	destination string // as it reads, without escapes
	start, end  int
	kind        string
}

const (
	kindMarkdown = "Markdown"
	kindWiki     = "Wiki"
)

// The same dialect as references.rs. A link that only v0.5 sees is rewritten by
// it alone, so a doubtful one is left out here.
var markdown = goldmark.New(
	goldmark.WithExtensions(extension.Table),
	goldmark.WithParserOptions(
		// Without the rest of the extension, which drops notes nothing refers to.
		parser.WithBlockParsers(util.Prioritized(extension.NewFootnoteBlockParser(), 999)),
		parser.WithInlineParsers(
			util.Prioritized(extension.NewFootnoteParser(), 101),
			util.Prioritized(wikiParser{}, 199), // before links
		),
	),
).Parser()

var wikiLinks = parser.NewContextKey()

type wikiParser struct{}

func (wikiParser) Trigger() []byte { return []byte{'!', '['} }

func (wikiParser) Parse(_ ast.Node, block mdtext.Reader, pc parser.Context) ast.Node {
	line, _ := block.PeekLine()
	opening := 0
	if line[0] == '!' {
		opening = 1
	}
	inner, found := bytes.CutPrefix(line[opening:], []byte("[["))
	if !found {
		return nil
	}
	end := bytes.Index(inner, []byte("]]"))
	if end < 0 {
		return nil
	}
	inner = inner[:end]
	target, _, _ := bytes.Cut(inner, []byte("|"))
	if len(target) == 0 || bytes.ContainsAny(inner, "[]`<>\\\n") {
		return nil
	}
	link := ast.NewLink() // so that no other link can be around it
	link.Destination = bytes.TrimSpace(target)
	known, _ := pc.Get(wikiLinks).(map[ast.Node]bool)
	if known == nil {
		known = map[ast.Node]bool{}
		pc.Set(wikiLinks, known)
	}
	known[link] = true
	block.Advance(opening + 2 + end + 2)
	return link
}

// scanReferences finds each destination in the text once.
func scanReferences(content string) []reference {
	if !strings.Contains(content, "[[") && !strings.Contains(content, "](") && !strings.Contains(content, "]:") {
		return nil
	}
	source := []byte(content)
	source = source[:len(source):len(source)]
	pc := parser.NewContext()
	var found []reference
	seen := map[[2]int]bool{}
	add := func(raw []byte, kind string) {
		// The parser returns parts of the source, unless it had to change them.
		start := cap(source) - cap(raw)
		end := start + len(raw)
		if len(raw) == 0 || start < 0 || end > len(source) || &source[start] != &raw[0] || seen[[2]int{start, end}] {
			return
		}
		seen[[2]int{start, end}] = true
		destination := raw
		if kind == kindMarkdown {
			destination = util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(raw)))
		}
		found = append(found, reference{string(destination), start, end, kind})
	}
	root := markdown.Parse(mdtext.NewReader(source), parser.WithContext(pc))
	for _, definition := range pc.References() {
		add(definition.Destination(), kindMarkdown)
	}
	wiki, _ := pc.Get(wikiLinks).(map[ast.Node]bool)
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			switch node := node.(type) {
			case *ast.Link:
				if wiki[node] {
					add(node.Destination, kindWiki)
				} else {
					add(node.Destination, kindMarkdown)
				}
			case *ast.Image:
				add(node.Destination, kindMarkdown)
			}
		}
		return ast.WalkContinue, nil
	})
	return found
}
