package clientreport

import (
	"strconv"
	"strings"
	"time"
)

// Language — мова звіту. Порожня означає українську.
type Language string

const (
	Ukrainian Language = "uk"
	English   Language = "en"
)

var months = [...]string{"січня", "лютого", "березня", "квітня", "травня", "червня", "липня", "серпня", "вересня", "жовтня", "листопада", "грудня"}

// Date пише місяць словом: 02/01 американець і європеєць прочитають по-різному.
func (l Language) Date(at time.Time) string {
	if l == English {
		return at.Format("2 January 2006")
	}
	return strconv.Itoa(at.Day()) + " " + months[at.Month()-1] + " " + strconv.Itoa(at.Year())
}

// Number ділить тисячі так, як заведено в мові: 1 484 або 1,484.
func (l Language) Number(n int) string {
	if l == English {
		return strings.ReplaceAll(Number(n), nbsp, ",")
	}
	return Number(n)
}

// Gain — скільки балів додасть правка: +6,1 або +6.1.
func (l Language) Gain(points float64) string {
	if l == English {
		return strings.Replace(Gain(points), ",", ".", 1)
	}
	return Gain(points)
}

// Noun — слово у формах, яких вимагає число. Англійській досить двох.
type Noun struct{ One, Few, Many, EnglishOne, EnglishMany string }

var (
	Page    = Noun{"сторінка", "сторінки", "сторінок", "page", "pages"}
	checked = Noun{"сторінку", "сторінки", "сторінок", "page", "pages"}
	after   = Noun{"правки", "правок", "правок", "fix", "fixes"}
)

func (l Language) Count(n int, noun Noun) string {
	if l != English {
		return Count(n, noun.One, noun.Few, noun.Many)
	}
	if n == 1 {
		return "1 " + noun.EnglishOne
	}
	return l.Number(n) + " " + noun.EnglishMany
}

// pick вибирає текст мовою звіту.
func (l Language) pick(ukrainian, english string) string {
	if l == English {
		return english
	}
	return ukrainian
}
