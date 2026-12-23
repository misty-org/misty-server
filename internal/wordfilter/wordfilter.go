// Package wordfilter refuses text with slurs, sexual content about minors or explicit threats.
//
// The list is short on purpose. It leaves out ordinary swearing and any word that also has an
// everyday meaning or is harmless in another language. People report what it misses.
package wordfilter

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

const (
	child   = `(?:child|children|childs|kid|kids|kiddie|kiddy|toddler|toddlers|preteen|preteens|underage|minor|minors)`
	porn    = `(?:porn|porno|pornography|nudes|hentai|erotica)`
	intent  = `(?:i will|i shall|ill|imma|(?:im|i am|we are) (?:going to|gonna)|gonna|we will)`
	filler  = `(?: (?:fucking|literally|personally|find you and|hunt you down and|come and))?`
	target  = `(?:you|u|ya|your (?:family|kids|children|wife|husband|mom|mum|mother|dad|father|parents|son|daughter))`
	place   = `(?:school|office|church|mosque|synagogue|temple|house|home|workplace)`
	peoples = `(?:jews|muslims|christians|hindus|blacks|whites|asians|arabs|mexicans|immigrants|gays|lesbians|trans people)`
)

// Every pattern runs on lowercase words with one space between them and one at each end.
var refused = regexp.MustCompile(strings.Join([]string{
	// Slurs, also inside a longer word such as a username. "Snigger" and "niggard" are not slurs.
	`[^s]n+i+g{2,}(?:e+r|a+[^r])`,
	`f+a+g{2,}o+t`,
	// Slurs only as whole words.
	` (?:kikes|spics|gooks?|wetbacks?|beaners?|ragheads?|towelheads?|jigaboos?|niglets?|shemales?|trann(?:y|ys|ies)|porch monkeys?|ching chong) `,
	// Sexual content about minors.
	child + ` ?` + porn + ` `,
	` (?:underage|preteen|toddler|kiddie|kiddy) ?sex `,
	` sex with (?:(?:a|an|the|my|your|little|young) )*` + child + ` `,
	` (?:lolicon|shotacon|jailbait) `,
	// Explicit threats.
	` ` + intent + filler + ` (?:kill|murder|rape|stab|strangle|behead|lynch) ` + target + ` `,
	` ` + intent + filler + ` slit your throat `,
	` ` + intent + filler + ` (?:bomb|shoot up|burn down) (?:the|your|this|that|a) ` + place + ` `,
	` (?:kill|gas|exterminate|lynch) (?:all )?(?:the )?` + peoples + ` `,
}, `|`))

var lookalikes = strings.NewReplacer("0", "o", "1", "i", "3", "e", "4", "a", "5", "s", "7", "t", "@", "a", "$", "s", "!", "i")

// Allows reports whether people may post text.
func Allows(text string) bool {
	text = strings.Map(func(character rune) rune {
		switch {
		case unicode.In(character, unicode.Mn, unicode.Cf), character == '\'', character == '’':
			return -1
		}
		return unicode.ToLower(character)
	}, norm.NFKD.String(text))
	return !refused.MatchString(words(text)) && !refused.MatchString(words(lookalikes.Replace(text)))
}

// words spaces out the words in text, then adds each word that was spelled out letter by letter.
func words(text string) string {
	var out, spelled, letters strings.Builder
	count := 0
	endLetters := func() {
		if count > 2 {
			spelled.WriteString(" | " + letters.String())
		}
		letters.Reset()
		count = 0
	}
	for _, word := range strings.FieldsFunc(text, func(character rune) bool {
		return !unicode.IsLetter(character) && !unicode.IsDigit(character)
	}) {
		out.WriteString(" " + word)
		if len([]rune(word)) == 1 {
			letters.WriteString(word)
			count++
		} else {
			endLetters()
		}
	}
	endLetters()
	return out.String() + spelled.String() + " "
}
