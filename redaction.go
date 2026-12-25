package main

import (
	"github.com/igor-zatochniy/seo-auditor/internal/geo"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

const maxStoredErrorLength = 1000

var sensitiveQueryKeys = map[string]struct{}{
	"token":             {},
	"accesstoken":       {},
	"apikey":            {},
	"key":               {},
	"secret":            {},
	"clientsecret":      {},
	"privatekey":        {},
	"password":          {},
	"signature":         {},
	"sig":               {},
	"xamzsignature":     {},
	"xgoogsignature":    {},
	"code":              {},
	"authorization":     {},
	"auth":              {},
	"authtoken":         {},
	"jwt":               {},
	"idtoken":           {},
	"refreshtoken":      {},
	"session":           {},
	"sessionid":         {},
	"xamzcredential":    {},
	"xamzsecuritytoken": {},
	// Особисті дані відвідувачів, які трапляються в посиланнях і журналах сервера.
	"email":    {},
	"mail":     {},
	"phone":    {},
	"tel":      {},
	"login":    {},
	"username": {},
	"pwd":      {},
	"pass":     {},
	"otp":      {},
	"pin":      {},
	"sid":      {},
}

var sensitiveQueryKeyFragments = []string{
	"token",
	"secret",
	"signature",
	"credential",
	"password",
	"passwd",
	"privatekey",
	"apikey",
	"accesskey",
	"session",
	"authorization",
	"jwt",
	"sessid",
	"useremail",
}

var urlInTextPattern = regexp.MustCompile(`https?://[^\s"'<>«»“”„]+`)

func redactURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}

	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "[invalid-url]"
	}

	parsed.RawQuery = redactQuery(parsed.RawQuery)
	parsed.User = nil
	parsed.Fragment = ""

	return parsed.String()
}

// redactQuery приховує лише секрети. Звичайні параметри, наприклад page=2 або
// розмір товару, залишаються: без них різні сторінки у звіті не відрізнити, а
// посилання веде не туди. Порядок і кодування решти параметрів не змінюються.
func redactQuery(raw string) string {
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, "&")
	for i, part := range parts {
		key, value, found := strings.Cut(part, "=")
		if !found {
			value, key = key, ""
		}
		name, err := url.QueryUnescape(key)
		if err != nil {
			name = key
		}
		text, err := url.QueryUnescape(value)
		if err != nil {
			text = value
		}
		switch {
		case value == "":
		case isSensitiveQueryKey(name) || looksLikeSecret(text):
			parts[i] = key + "=" + redactedQueryValue
			if !found {
				parts[i] = redactedQueryValue
			}
		}
	}
	return strings.Join(parts, "&")
}

const (
	redactedQueryLabel = "[REDACTED]"
	redactedQueryValue = "%5BREDACTED%5D"
)

// Ключ не завжди видає секрет: JWT, адреси пошти та довгі випадкові рядки
// приховуємо за самим значенням.
var secretValuePattern = regexp.MustCompile(`^(?:eyJ[A-Za-z0-9_-]{8,}|[^@\s/]+@[^@\s/]+\.[A-Za-z]{2,})`)

const minSecretValueLength = 24

func looksLikeSecret(value string) bool {
	if value == redactedQueryLabel {
		return false
	}
	if secretValuePattern.MatchString(value) {
		return true
	}
	if len(value) < minSecretValueLength || strings.Contains(value, "://") {
		return false
	}
	// Випадковий рядок не має слів: у ньому впереміш великі й малі літери та
	// цифри або лише шістнадцяткові знаки. Назви товарів і фільтри мають роздільники.
	run, hex, lower, upper, digit := 0, true, false, false, false
	mixed := false
	flush := func() {
		if run >= minSecretValueLength && digit && (hex || lower && upper) {
			mixed = true
		}
		run, hex, lower, upper, digit = 0, true, false, false, false
	}
	for _, r := range value {
		switch {
		case r >= '0' && r <= '9':
			digit = true
		case r >= 'a' && r <= 'z':
			lower, hex = true, hex && r <= 'f'
		case r >= 'A' && r <= 'Z':
			upper, hex = true, hex && r <= 'F'
		case r == '+' || r == '/' || r == '=':
			hex = false
		default:
			flush()
			continue
		}
		run++
	}
	flush()
	return mixed
}

func isSensitiveQueryKey(key string) bool {
	normalized := normalizeQueryKey(key)
	if _, sensitive := sensitiveQueryKeys[normalized]; sensitive {
		return true
	}
	for _, fragment := range sensitiveQueryKeyFragments {
		if strings.Contains(normalized, fragment) {
			return true
		}
	}
	return false
}

func normalizeQueryKey(key string) string {
	lower := strings.ToLower(strings.TrimSpace(key))
	var builder strings.Builder
	builder.Grow(len(lower))
	for _, r := range lower {
		switch r {
		case '_', '-', '.', ' ':
			continue
		default:
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

func redactText(raw string) string {
	if raw == "" {
		return ""
	}

	return urlInTextPattern.ReplaceAllStringFunc(raw, func(candidate string) string {
		urlValue, suffix := trimTrailingURLPunctuation(candidate)
		// Адресу без секретів лишаємо такою, якою її написано: інакше кирилиця в анкорі стане кодами.
		if parsed, err := url.Parse(urlValue); err == nil && parsed.User == nil && parsed.Fragment == "" && redactQuery(parsed.RawQuery) == parsed.RawQuery {
			return candidate
		}
		return redactURL(urlValue) + suffix
	})
}

func sanitizeErrorMessage(message string) string {
	return truncateStoredErrorMessage(redactText(storableText(message)))
}

// PostgreSQL TEXT не приймає U+0000 та некоректний UTF-8. Одна така сторінка
// не повинна зривати запис результату й увесь аудит.
func storableText(value string) string {
	if strings.IndexByte(value, 0) >= 0 {
		value = strings.ReplaceAll(value, "\x00", "\uFFFD")
	}
	return strings.ToValidUTF8(value, "\uFFFD")
}

func sanitizeError(err error) string {
	if err == nil {
		return ""
	}
	return sanitizeErrorMessage(err.Error())
}

func sanitizeSEODataForStorage(data SEOData) SEOData {
	if data.International != nil {
		copy := *data.International
		copy.Links = append(copy.Links[:0:0], copy.Links...)
		for i := range copy.Links {
			copy.Links[i].URL = redactURL(copy.Links[i].URL)
			copy.Links[i].Language = sanitizeGEOTextForStorage(copy.Links[i].Language, 64)
		}
		data.International = &copy
	}
	if data.Checks != nil {
		copy := *data.Checks
		if copy.Canonicals != nil {
			set := *copy.Canonicals
			set.URLs = append([]string(nil), set.URLs...)
			for i := range set.URLs {
				set.URLs[i] = sanitizeGEOTextForStorage(redactURL(set.URLs[i]), 1024)
			}
			copy.Canonicals = &set
		}
		for _, list := range []*[]string{&copy.EmptyAlt, &copy.MissingAlt} {
			images := append([]string(nil), *list...)
			for i := range images {
				images[i] = sanitizeGEOTextForStorage(redactURL(images[i]), 400)
			}
			*list = images
		}
		if copy.HeadBreak != nil {
			head := *copy.HeadBreak
			head.Element = sanitizeGEOTextForStorage(head.Element, 100)
			copy.HeadBreak = &head
		}
		data.Checks = &copy
	}
	if data.Rendering != nil {
		data.Rendering.Sanitize(func(v string) string { return sanitizeGEOTextForStorage(v, 8192) }, redactURL)
	}
	if data.GEO != nil {
		signals := *data.GEO
		signals.Excerpt = sanitizeGEOTextForStorage(signals.Excerpt, 2000)
		signals.Headings = sanitizeGEOTextForStorage(signals.Headings, 800)
		signals.FirstParagraph = sanitizeGEOTextForStorage(signals.FirstParagraph, 600)
		if signals.Entities != nil {
			copy := *signals.Entities
			clean := func(records []geo.EntityRecord) []geo.EntityRecord {
				result := append([]geo.EntityRecord(nil), records...)
				for i := range result {
					result[i].Name = sanitizeGEOTextForStorage(result[i].Name, 200)
					result[i].Types = append([]string(nil), result[i].Types...)
					for j := range result[i].Types {
						result[i].Types[j] = sanitizeGEOTextForStorage(result[i].Types[j], 100)
					}
					result[i].SameAs = append([]string(nil), result[i].SameAs...)
					for j := range result[i].SameAs {
						result[i].SameAs[j] = redactURL(result[i].SameAs[j])
					}
				}
				return result
			}
			copy.Organizations, copy.Authors = clean(copy.Organizations), clean(copy.Authors)
			copy.Publishers, copy.ProductBrands = clean(copy.Publishers), clean(copy.ProductBrands)
			signals.Entities = &copy
		}
		if signals.Blocks != nil {
			copy := *signals.Blocks
			copy.Items = append([]geo.TextBlock(nil), copy.Items...)
			for i := range copy.Items {
				copy.Items[i].Text = sanitizeGEOTextForStorage(copy.Items[i].Text, 500)
				copy.Items[i].Heading = sanitizeGEOTextForStorage(copy.Items[i].Heading, 200)
			}
			signals.Blocks = &copy
		}
		if signals.Performance != nil {
			copy := *signals.Performance
			copy.Error = sanitizeGEOTextForStorage(copy.Error, 1000)
			signals.Performance = &copy
		}
		data.GEO = &signals
		data.GEO.Eligibility = geo.EvaluateEligibility(data.GEO)
	}
	data.URL = redactURL(data.URL)
	data.RedirectURL = redactURL(data.RedirectURL)
	data.CanonicalURL = redactURL(data.CanonicalURL)
	data.OGImage = redactURL(data.OGImage)
	data.ErrorMessage = sanitizeErrorMessage(data.ErrorMessage)
	data.URL, data.SafeURLTruncated, data.SafeURLOriginalLength = limitStorageString(data.URL, storageURLMaxRunes)
	data.RedirectURL, data.RedirectURLTruncated, data.RedirectURLOriginalLength = limitStorageString(data.RedirectURL, storageURLMaxRunes)
	data.Title, data.TitleTruncated, data.TitleOriginalLength = limitStorageStringPreservingMetadata(
		data.Title, storageTitleMaxRunes, data.TitleTruncated, data.TitleOriginalLength,
	)
	data.Description, _, _ = limitStorageString(data.Description, storageDescriptionMaxRunes)
	data.H1, data.H1Truncated, data.H1OriginalLength = limitStorageStringPreservingMetadata(
		data.H1, storageH1MaxRunes, data.H1Truncated, data.H1OriginalLength,
	)
	data.OGTitle, data.OGTitleTruncated, data.OGTitleOriginalLength = limitStorageStringPreservingMetadata(
		data.OGTitle, storageTitleMaxRunes, data.OGTitleTruncated, data.OGTitleOriginalLength,
	)
	data.OGDescription, _, _ = limitStorageString(data.OGDescription, storageDescriptionMaxRunes)
	data.OGImage, data.OGImageTruncated, data.OGImageOriginalLength = limitStorageStringPreservingMetadata(
		data.OGImage, storageURLMaxRunes, data.OGImageTruncated, data.OGImageOriginalLength,
	)
	data.TwitterCard, data.TwitterCardTruncated, data.TwitterCardOriginalLength = limitStorageStringPreservingMetadata(
		data.TwitterCard, storageTwitterCardMaxRunes, data.TwitterCardTruncated, data.TwitterCardOriginalLength,
	)
	data.CanonicalURL, data.CanonicalURLTruncated, data.CanonicalURLOriginalLength = limitStorageStringPreservingMetadata(
		data.CanonicalURL, storageURLMaxRunes, data.CanonicalURLTruncated, data.CanonicalURLOriginalLength,
	)
	data.MetaRobots, data.MetaRobotsTruncated, data.MetaRobotsOriginalLength = limitStorageStringPreservingMetadata(
		data.MetaRobots, storageRobotsTagMaxRunes, data.MetaRobotsTruncated, data.MetaRobotsOriginalLength,
	)
	data.XRobotsTag, data.XRobotsTagTruncated, data.XRobotsTagOriginalLength = limitStorageStringPreservingMetadata(
		data.XRobotsTag, storageRobotsTagMaxRunes, data.XRobotsTagTruncated, data.XRobotsTagOriginalLength,
	)
	return data
}

func sanitizeGEOTextForStorage(value string, maxRunes int) string {
	// PostgreSQL JSONB не приймає U+0000 навіть у JSON escape-послідовності.
	return truncateRunes(redactText(storableText(value)), maxRunes)
}

func limitStorageStringPreservingMetadata(
	value string,
	maxRunes int,
	alreadyTruncated bool,
	originalLength int,
) (string, bool, int) {
	limitedValue, truncatedNow, measuredLength := limitStorageString(value, maxRunes)
	if !alreadyTruncated {
		return limitedValue, truncatedNow, measuredLength
	}
	if originalLength < measuredLength {
		originalLength = measuredLength
	}
	return limitedValue, true, originalLength
}

func limitStorageString(value string, maxRunes int) (string, bool, int) {
	value = storableText(value)
	originalLength := utf8.RuneCountInString(value)
	if originalLength <= maxRunes {
		return value, false, 0
	}
	return truncateRunes(value, maxRunes), true, originalLength
}

func truncateRunes(value string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runeCount := 0
	for index := range value {
		if runeCount == maxRunes {
			return value[:index]
		}
		runeCount++
	}
	return value
}

func truncateStoredErrorMessage(message string) string {
	if len(message) <= maxStoredErrorLength {
		return message
	}

	end := 0
	for end < len(message) {
		_, size := utf8.DecodeRuneInString(message[end:])
		if end+size > maxStoredErrorLength {
			break
		}
		end += size
	}
	return message[:end] + "..."
}

func trimTrailingURLPunctuation(raw string) (string, string) {
	urlValue := raw
	suffix := ""
	for len(urlValue) > 0 {
		last := urlValue[len(urlValue)-1]
		if !strings.ContainsRune(".,;:)]}", rune(last)) {
			break
		}
		urlValue = urlValue[:len(urlValue)-1]
		suffix = string(last) + suffix
	}
	return urlValue, suffix
}
