package fakellm

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

// utterance is one piece of content with the speaker it is attributed to ("" when none).
type utterance struct {
	speaker, text string
}

var (
	speakerKeys = []string{"speaker", "role", "name", "author", "who", "user"}
	textKeys    = []string{"content", "text", "message", "note", "body", "value"}
)

// utterances turns content into speaker-attributed lines: a JSON array of messages, JSONL, or plain
// text where a leading "Name:" on a line names the speaker.
func utterances(content string) []utterance {
	trimmed := strings.TrimSpace(content)
	if strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{") {
		if us, ok := jsonUtterances(trimmed); ok {
			return us
		}
	}
	var out []utterance
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		out = append(out, splitSpeaker(line))
	}
	return out
}

func jsonUtterances(s string) ([]utterance, bool) {
	var arr []json.RawMessage
	if json.Unmarshal([]byte(s), &arr) == nil {
		var out []utterance
		for _, raw := range arr {
			u, ok := objectUtterance(raw)
			if !ok {
				return nil, false
			}
			out = append(out, u)
		}
		return out, len(out) > 0
	}
	var out []utterance
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		u, ok := objectUtterance(json.RawMessage(line))
		if !ok {
			return nil, false
		}
		out = append(out, u)
	}
	return out, len(out) > 0
}

func objectUtterance(raw json.RawMessage) (utterance, bool) {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return utterance{}, false
	}
	var u utterance
	for _, k := range speakerKeys {
		if v, ok := m[k].(string); ok && v != "" {
			u.speaker = v
			break
		}
	}
	for _, k := range textKeys {
		if v, ok := m[k].(string); ok && v != "" {
			u.text = v
			break
		}
	}
	if u.text == "" {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		var parts []string
		for _, k := range keys {
			if v, ok := m[k].(string); ok && v != "" {
				parts = append(parts, k+": "+v)
			}
		}
		u.text = strings.Join(parts, "; ")
	}
	return u, true
}

func splitSpeaker(line string) utterance {
	i := strings.Index(line, ": ")
	if i <= 0 || i > 40 {
		return utterance{text: line}
	}
	head := line[:i]
	words := strings.Fields(head)
	if len(words) == 0 || len(words) > 3 {
		return utterance{text: line}
	}
	for _, w := range words {
		r, _ := utf8.DecodeRuneInString(w)
		if !unicode.IsLetter(r) {
			return utterance{text: line}
		}
	}
	return utterance{speaker: head, text: strings.TrimSpace(line[i+2:])}
}

var abbreviations = map[string]bool{
	"mr": true, "mrs": true, "ms": true, "dr": true, "st": true, "prof": true, "vs": true, "etc": true,
	"e.g": true, "i.e": true, "z.b": true, "nr": true, "str": true, "ул": true, "г": true, "д": true, "др": true,
}

// sentences splits text at . ! ? … followed by whitespace, except after an abbreviation or a number
// ("5. März").
func sentences(text string) []string {
	var out []string
	start := 0
	rs := []rune(text)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		if r != '.' && r != '!' && r != '?' && r != '…' && r != '。' {
			continue
		}
		j := i + 1
		for j < len(rs) && strings.ContainsRune(`"'”“»«)]`, rs[j]) {
			j++
		}
		if j < len(rs) && !unicode.IsSpace(rs[j]) {
			continue
		}
		if r == '.' {
			k := i
			for k > start && !unicode.IsSpace(rs[k-1]) {
				k--
			}
			prev := pyfmt.CaseFold(string(rs[k:i]))
			if abbreviations[prev] || (prev != "" && strings.Trim(prev, "0123456789") == "") {
				continue
			}
		}
		if s := strings.TrimSpace(string(rs[start:j])); s != "" {
			out = append(out, s)
		}
		start = j
	}
	if s := strings.TrimSpace(string(rs[start:])); s != "" {
		out = append(out, s)
	}
	return out
}

type word struct {
	text       string
	start, end int
}

func words(s string) []word {
	var out []word
	start := -1
	for i, r := range s {
		if pyre.IsWord(r) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			out = append(out, word{s[start:i], start, i})
			start = -1
		}
	}
	if start >= 0 {
		out = append(out, word{s[start:], start, len(s)})
	}
	return out
}

func wordCount(s string) int { return len(words(s)) }

var stopwords = setOf(
	// en
	"I", "We", "You", "He", "She", "It", "They", "My", "Our", "Your", "His", "Her", "Its", "Their", "Me", "Us",
	"The", "A", "An", "And", "But", "Or", "So", "Then", "When", "While", "After", "Before", "On", "In", "At", "To",
	"For", "Of", "From", "By", "With", "As", "If", "Because", "This", "That", "These", "Those", "There", "Here",
	"Today", "Yesterday", "Tomorrow", "Hi", "Hey", "Hello", "Thanks", "Thank", "Yes", "No", "Ok", "Okay", "Also",
	"Last", "Next", "Every", "Each", "All", "Some", "Note", "Reply", "Message", "About", "Please", "Sure", "Well",
	"What", "Who", "Where", "Why", "How", "Which", "Afterwards", "Meanwhile", "However", "Finally", "First", "Not", "Do", "Did", "Does", "Is", "Was", "Are", "Were", "Be",
	"Will", "Would", "Can", "Could", "Should", "Let", "Just", "Still", "Now", "Later", "Again", "Over", "Under",
	"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday",
	"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December",
	// ru
	"Я", "Мы", "Ты", "Вы", "Он", "Она", "Оно", "Они", "Мой", "Моя", "Моё", "Мои", "Наш", "Наша", "Наши", "Его", "Её", "Их",
	"Это", "Этот", "Эта", "Эти", "Тот", "Та", "В", "Во", "На", "Но", "И", "А", "Или", "По", "С", "Со", "У", "Из", "Для",
	"О", "Об", "К", "Ко", "От", "До", "За", "При", "После", "Перед", "Когда", "Потом", "Затем", "Также", "Тоже", "Да",
	"Нет", "Вчера", "Сегодня", "Завтра", "Позавчера", "Привет", "Спасибо", "Здравствуйте", "Как", "Что", "Кто", "Где",
	"Почему", "Не", "Уже", "Ещё", "Еще", "Все", "Всё", "Каждый", "Каждую", "Прошлой", "Прошлый", "Прошлом",
	"Понедельник", "Вторник", "Среда", "Среду", "Четверг", "Пятница", "Пятницу", "Суббота", "Субботу", "Воскресенье",
	"Январь", "Февраль", "Март", "Апрель", "Май", "Июнь", "Июль", "Август", "Сентябрь", "Октябрь", "Ноябрь", "Декабрь",
	// de
	"Ich", "Wir", "Du", "Ihr", "Er", "Sie", "Es", "Mein", "Meine", "Unser", "Unsere", "Sein", "Seine", "Ihre",
	"Der", "Die", "Das", "Den", "Dem", "Des", "Ein", "Eine", "Einen", "Einem", "Und", "Aber", "Oder", "Am", "Im", "Auf",
	"Mit", "Von", "Vom", "Zu", "Zum", "Zur", "Bei", "Beim", "Aus", "Für", "Nach", "Vor", "Als", "Wenn", "Dann", "Auch",
	"Ja", "Nein", "Seit", "Anfang", "Mitte", "Ende", "Gestern", "Heute", "Morgen", "Vorgestern", "Übermorgen", "Hallo", "Danke", "Diese", "Dieser", "Dieses",
	"Nicht", "Noch", "Schon", "Jeden", "Jede", "Letzten", "Letzte", "Letztes", "Nächsten", "Wie", "Was", "Wer", "Wo", "Warum",
	"Montag", "Dienstag", "Mittwoch", "Donnerstag", "Freitag", "Samstag", "Sonntag",
	"Januar", "Jänner", "Februar", "März", "Mai", "Juni", "Juli", "Oktober", "Dezember",
)

func setOf(xs ...string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

var firstPerson = setOf("i", "me", "my", "mine", "myself", "я", "мне", "меня", "мой", "моя", "моё", "мои", "мною",
	"ich", "mir", "mich", "mein", "meine", "meinen", "meinem", "meiner")

func capitalised(w string) bool {
	r, _ := utf8.DecodeRuneInString(w)
	return unicode.IsUpper(r) && utf8.RuneCountInString(w) >= 2 && !isNumeric(w)
}

func isNumeric(w string) bool {
	for _, r := range w {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// knownNames are capitalised non-stopwords seen anywhere but at a sentence start, plus speakers.
func knownNames(sents []string, speakers []string) map[string]bool {
	known := map[string]bool{}
	for _, s := range speakers {
		for _, w := range words(s) {
			known[w.text] = true
		}
	}
	for _, s := range sents {
		for i, w := range words(s) {
			if i > 0 && capitalised(w.text) && !stopwords[w.text] {
				known[w.text] = true
			}
		}
	}
	return known
}

// entities are runs of capitalised words joined by single spaces, stopwords removed; a run that
// starts the sentence keeps its first word only when that word is a known name or the run is
// longer than one word.
func entities(sent string, known map[string]bool, limit int) []string {
	ws := words(sent)
	var out []string
	add := func(run []word) {
		for len(run) > 0 && stopwords[run[0].text] {
			run = run[1:]
		}
		for len(run) > 0 && stopwords[run[len(run)-1].text] {
			run = run[:len(run)-1]
		}
		if len(run) == 0 {
			return
		}
		e := sent[run[0].start:run[len(run)-1].end]
		if !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	var run []word
	runAtStart := false
	flush := func() {
		if len(run) == 0 {
			return
		}
		if runAtStart && len(run) == 1 && !known[run[0].text] {
			run = nil
			return
		}
		add(run)
		run = nil
	}
	for i, w := range ws {
		if !capitalised(w.text) || stopwords[w.text] && len(run) == 0 {
			flush()
			continue
		}
		if len(run) > 0 && !joins(sent, run[len(run)-1], w) {
			flush()
		}
		if len(run) == 0 {
			runAtStart = i == 0
		}
		run = append(run, w)
	}
	flush()
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func mentionsFirstPerson(sent string) bool {
	for _, w := range words(sent) {
		if firstPerson[pyfmt.CaseFold(w.text)] {
			return true
		}
	}
	return false
}

var causalCues = setOf("because", "therefore", "thus", "hence", "consequently", "since",
	"потому", "поэтому", "поскольку", "вследствие", "так", "weil", "deshalb", "daher", "darum", "deswegen", "dadurch")

func hasCausalCue(sent string) bool {
	ws := words(sent)
	for i, w := range ws {
		f := pyfmt.CaseFold(w.text)
		if f == "так" {
			if i+1 < len(ws) && pyfmt.CaseFold(ws[i+1].text) == "как" {
				return true
			}
			continue
		}
		if causalCues[f] {
			return true
		}
		if f == "result" && i > 0 && pyfmt.CaseFold(ws[i-1].text) == "a" {
			return true
		}
	}
	return false
}

// joins reports whether next continues prev's entity: a single space, or ". " after an abbreviation ("St. Märgen").
func joins(sent string, prev, next word) bool {
	gap := sent[prev.end:next.start]
	return gap == " " || gap == ". " && abbreviations[pyfmt.CaseFold(prev.text)]
}

// similarity returns the Jaccard index and the overlap coefficient of the word sets of a and b.
func similarity(a, b string) (jaccard, overlap float64) {
	sa, sb := map[string]bool{}, map[string]bool{}
	for _, w := range devstubTokens(a) {
		sa[w] = true
	}
	for _, w := range devstubTokens(b) {
		sb[w] = true
	}
	if len(sa) == 0 || len(sb) == 0 {
		if len(sa) == len(sb) {
			return 1, 1
		}
		return 0, 0
	}
	inter := 0
	for w := range sa {
		if sb[w] {
			inter++
		}
	}
	return float64(inter) / float64(len(sa)+len(sb)-inter), float64(inter) / float64(min(len(sa), len(sb)))
}
