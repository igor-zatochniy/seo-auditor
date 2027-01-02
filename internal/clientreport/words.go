package clientreport

import (
	"math"
	"net/mail"
	"strconv"
	"strings"
	"unicode"
)

const nbsp = "\u00a0"

// Number ділить тисячі нерозривним пробілом: 1 484.
func Number(n int) string {
	digits := strconv.Itoa(n)
	var result strings.Builder
	for i, digit := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			result.WriteString(nbsp)
		}
		result.WriteRune(digit)
	}
	return result.String()
}

// Count ставить слово у форму, якої вимагає число: 1 сторінка, 2 сторінки, 5 сторінок.
func Count(n int, one, few, many string) string {
	form := many
	switch last, tens := n%10, n%100; {
	case last == 1 && tens != 11:
		form = one
	case last >= 2 && last <= 4 && (tens < 12 || tens > 14):
		form = few
	}
	return Number(n) + " " + form
}

// Whole округлює оцінку. 100 означає, що виправляти нічого, тому 99,6 до неї не округлюємо.
func Whole(score float64) int {
	if score < 100 {
		return min(99, int(math.Round(score)))
	}
	return 100
}

// Gain — скільки балів додасть правка: +6,1.
func Gain(points float64) string {
	if points <= 0 {
		return ""
	}
	if points < 0.05 {
		return "<0,1"
	}
	text := strconv.FormatFloat(math.Round(points*10)/10, 'f', -1, 64)
	return "+" + strings.Replace(text, ".", ",", 1)
}

// contactLink робить із контакту посилання: сайт, Telegram, пошта або телефон. Решту
// показуємо як є.
func contactLink(contact string) string {
	lower := strings.ToLower(contact)
	switch {
	case strings.HasPrefix(lower, "https://"), strings.HasPrefix(lower, "http://"):
		return contact
	case strings.ContainsAny(contact, " \t") && !phone(contact):
		return ""
	case strings.HasPrefix(contact, "@") && len(contact) > 1:
		return "https://t.me/" + contact[1:]
	case strings.Contains(contact, "@"):
		if address, err := mail.ParseAddress(contact); err == nil {
			return "mailto:" + address.Address
		}
		return ""
	case phone(contact):
		return "tel:" + strings.Map(func(r rune) rune {
			if r == '+' || unicode.IsDigit(r) {
				return r
			}
			return -1
		}, contact)
	case strings.Contains(contact, "."):
		return "https://" + contact
	}
	return ""
}

func phone(text string) bool {
	digits := 0
	for _, char := range text {
		switch {
		case char >= '0' && char <= '9':
			digits++
		case !strings.ContainsRune("+ ()-", char):
			return false
		}
	}
	return digits >= 7 && digits <= 15
}

// printable — адреса без https://, щоб її можна було переписати з паперу.
func printable(address string) string {
	return strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(address, "https://"), "http://"), "/")
}
