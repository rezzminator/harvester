package harvest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"regexp"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/rezzminator/harvester/internal/obs"
)

// consentContainerPattern names the id, class or test id of a consent manager's
// container (OneTrust, Didomi, Quantcast/TCF, Cookiebot, Usercentrics,
// TrustArc, Sourcepoint, Ethyca Fides, and a generic cookie/consent banner).
// Their vendor lists name Cloudflare, reCAPTCHA or Turnstile as cookie
// providers, which a challenge gate would otherwise read as a bot wall, and
// their dialogs are never the page's content (convertHTML drops them on
// every rung).
var consentContainerPattern = regexp.MustCompile(
	`(?i)onetrust|didomi|qc-cmp|cookiebot|usercentrics|truste[-_]|trustarc|sp_message|fides[-_]|` +
		`\bcmp\b|cmp-|consent|cookie-?banner|cookie-?notice|cookie-?law|gdpr`,
)

// withoutConsentMarkup returns body with every consent-manager container
// removed, so a banner's vendor list never decides a challenge verdict. A body
// that does not parse is returned unchanged, with the reason logged.
func withoutConsentMarkup(body []byte) []byte {
	if !consentContainerPattern.Match(body) {
		return body
	}
	root, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		// html.Parse refuses a page nested past its 512-element open stack, as real pages are
		return withoutConsentTokens(body)
	}
	var drop []*html.Node
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode && consentContainer(node) {
			drop = append(drop, node)
			return
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(root)
	if len(drop) == 0 {
		return body
	}
	for _, node := range drop {
		node.Parent.RemoveChild(node)
	}
	var out bytes.Buffer
	if err := html.Render(&out, root); err != nil {
		obs.Logger(context.Background()).Warn(
			"harvest: consent markup kept, the page did not render back",
			obs.FieldErr,
			err.Error(),
		)
		return body
	}
	return out.Bytes()
}

// withoutConsentTokens is withoutConsentMarkup over the token stream, which has
// no depth limit: a consent container's start tag and everything up to its
// matching end tag are left out (a void one alone), every other token kept
// byte for byte. A container left open at the end, or a stream the tokenizer
// refuses, returns body unchanged.
func withoutConsentTokens(body []byte) []byte {
	tokens := html.NewTokenizer(bytes.NewReader(body))
	var out bytes.Buffer
	open, depth := "", 0 // the dropped container's tag, and how many of it are open
	for {
		kind := tokens.Next()
		if kind == html.ErrorToken {
			if err := tokens.Err(); !errors.Is(err, io.EOF) {
				obs.Logger(context.Background()).Warn("harvest: consent markup kept, the page did not parse",
					obs.FieldErr, err.Error())
				return body
			}
			if open != "" {
				return body
			}
			return out.Bytes()
		}
		raw := append([]byte(nil), tokens.Raw()...)
		if open != "" {
			if kind == html.StartTagToken || kind == html.EndTagToken {
				if name, _ := tokens.TagName(); string(name) == open && kind == html.StartTagToken {
					depth++
				} else if string(name) == open {
					depth--
				}
				if depth == 0 {
					open = ""
				}
			}
			continue
		}
		if kind == html.StartTagToken || kind == html.SelfClosingTagToken {
			token := tokens.Token()
			if consentContainer(&html.Node{Type: html.ElementNode, Data: token.Data, Attr: token.Attr}) {
				if kind == html.StartTagToken && !voidElements[token.DataAtom] {
					open, depth = token.Data, 1
				}
				continue
			}
		}
		out.Write(raw)
	}
}

// voidElements are the HTML elements that never take an end tag.
var voidElements = map[atom.Atom]bool{
	atom.Area: true, atom.Base: true, atom.Br: true, atom.Col: true, atom.Embed: true, atom.Hr: true,
	atom.Img: true, atom.Input: true, atom.Link: true, atom.Meta: true, atom.Source: true, atom.Track: true,
	atom.Wbr: true,
}

func consentContainer(node *html.Node) bool {
	return wallContainer(node, consentContainerPattern)
}
