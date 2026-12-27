// Package content beschreibt den Blockvertrag und lädt die Inhalte einer Site.
//
// Der Vertrag ist die einzige Quelle für drei Dinge: die Prüfung beim Build,
// die Felder, auf die sich jedes Theme verlassen darf, und später die Formulare
// im Studio (siehe `soliton schema`).
package content

type Kind string

const (
	Text     Kind = "text"     // eine Zeile
	LongText Kind = "longtext" // Absätze, getrennt durch Leerzeilen
	Image    Kind = "image"    // {"file": "...", "alt": "..."}
	Link     Kind = "link"     // {"label": "...", "target": "..."}
	List     Kind = "list"     // Liste von Einträgen mit eigenen Feldern
)

type Field struct {
	Name     string  `json:"name"`
	Label    string  `json:"label"`
	Help     string  `json:"help,omitempty"`
	Kind     Kind    `json:"kind"`
	Required bool    `json:"required,omitempty"`
	Max      int     `json:"max,omitempty"` // Zeichen bei Text, Einträge bei Listen
	Fields   []Field `json:"fields,omitempty"`
}

type BlockType struct {
	Type   string  `json:"type"`
	Label  string  `json:"label"`
	Help   string  `json:"help"`
	Fields []Field `json:"fields"`
}

func heading(required bool) []Field {
	return []Field{
		{Name: "eyebrow", Label: "Kleine Zeile darüber", Kind: Text, Max: 60},
		{Name: "title", Label: "Überschrift", Kind: Text, Required: required, Max: 120},
	}
}

func with(base []Field, more ...Field) []Field { return append(base, more...) }

// Blocks ist der vollständige Blockvertrag. Jedes Theme muss jeden Block
// darstellen können, damit ein Stilwechsel nie Inhalte verliert.
var Blocks = []BlockType{
	{"hero", "Einstieg", "Der erste Eindruck der Seite.", with(heading(true),
		Field{Name: "text", Label: "Einleitung", Kind: LongText, Max: 400},
		Field{Name: "image", Label: "Foto", Kind: Image},
		Field{Name: "primary", Label: "Hauptknopf", Kind: Link},
		Field{Name: "secondary", Label: "Zweiter Link", Kind: Link},
	)},
	{"text", "Text", "Freier Textabschnitt.", with(heading(false),
		Field{Name: "text", Label: "Text", Kind: LongText, Required: true, Max: 4000},
	)},
	{"cards", "Angebot", "Leistungen oder Themen in kurzen Einträgen.", with(heading(true),
		Field{Name: "text", Label: "Einleitung", Kind: LongText, Max: 600},
		Field{Name: "items", Label: "Einträge", Kind: List, Required: true, Max: 12, Fields: []Field{
			{Name: "tag", Label: "Stichwort", Kind: Text, Max: 60},
			{Name: "title", Label: "Titel", Kind: Text, Required: true, Max: 100},
			{Name: "text", Label: "Beschreibung", Kind: LongText, Max: 800},
		}},
	)},
	{"about", "Über mich", "Person oder Team mit Foto.", with(heading(true),
		Field{Name: "lead", Label: "Leitsatz", Kind: Text, Max: 300},
		Field{Name: "text", Label: "Text", Kind: LongText, Max: 3000},
		Field{Name: "image", Label: "Foto", Kind: Image},
	)},
	{"gallery", "Galerie", "Fotos mit optionaler Bildzeile.", with(heading(false),
		Field{Name: "text", Label: "Einleitung", Kind: LongText, Max: 600},
		Field{Name: "items", Label: "Fotos", Kind: List, Required: true, Max: 40, Fields: []Field{
			{Name: "image", Label: "Foto", Kind: Image, Required: true},
			{Name: "caption", Label: "Bildzeile", Kind: Text, Max: 140},
		}},
	)},
	{"steps", "Ablauf", "Schritte in einer festen Reihenfolge.", with(heading(true),
		Field{Name: "items", Label: "Schritte", Kind: List, Required: true, Max: 8, Fields: []Field{
			{Name: "title", Label: "Titel", Kind: Text, Required: true, Max: 80},
			{Name: "text", Label: "Beschreibung", Kind: LongText, Max: 500},
		}},
	)},
	{"faq", "Häufige Fragen", "Fragen und Antworten zum Aufklappen.", with(heading(true),
		Field{Name: "items", Label: "Fragen", Kind: List, Required: true, Max: 20, Fields: []Field{
			{Name: "title", Label: "Frage", Kind: Text, Required: true, Max: 160},
			{Name: "text", Label: "Antwort", Kind: LongText, Required: true, Max: 1500},
		}},
	)},
	{"booking", "Terminbuchung", "Freie Termine anzeigen und buchen lassen.", with(heading(true),
		Field{Name: "text", Label: "Einleitung", Kind: LongText, Max: 600},
	)},
	{"contact", "Kontakt", "Kontaktdaten und Formular.", with(heading(true),
		Field{Name: "text", Label: "Einleitung", Kind: LongText, Max: 600},
		Field{Name: "notice", Label: "Hinweis unter dem Formular", Kind: LongText, Max: 400},
	)},
}

func blockType(name string) *BlockType {
	for i := range Blocks {
		if Blocks[i].Type == name {
			return &Blocks[i]
		}
	}
	return nil
}
