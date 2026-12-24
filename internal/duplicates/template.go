package duplicates

import (
	"crypto/sha256"
	"encoding/binary"
	"strings"
	"unicode"
)

const (
	// TemplateSample — після стількох сторінок спільний текст сайту вже відомий.
	TemplateSample = 40
	// MinTemplateSample — на меншій кількості сторінок спільний текст не
	// відрізнити від справжніх дублів.
	MinTemplateSample = 8
	// Блок, який є щонайменше на 60% вибірки, належить меню, підвалу чи іншому шаблону.
	templateSharePercent = 60
	maxTemplateBlocks    = 4096
	maxPageTextBytes     = 2 << 20
)

// Block — текст між двома межами блоків HTML і ділянки сторінки, де він стоїть.
type Block struct {
	Text    string
	Regions uint8
}

// PageText збирає видимий текст сторінки блоками. Дані живуть лише до запису результату.
type PageText struct {
	Blocks   []Block
	current  strings.Builder
	regions  uint8
	bytes    int
	Overflow bool
}

func (p *PageText) Write(text []byte, regions uint8) {
	if p.Overflow || regions == 0 {
		return
	}
	if p.current.Len() > 0 && p.regions != regions {
		p.Boundary()
	}
	if p.bytes += len(text); p.bytes > maxPageTextBytes {
		p.Overflow, p.Blocks = true, nil
		p.current.Reset()
		return
	}
	p.regions = regions
	p.current.Write(text)
}

func (p *PageText) Boundary() {
	if text := p.current.String(); strings.TrimSpace(text) != "" {
		p.Blocks = append(p.Blocks, Block{Text: text, Regions: p.regions})
	}
	p.current.Reset()
}

// BlockHash не залежить від пробілів і регістру, але зберігає розділові знаки.
func BlockHash(text string) int64 {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.Join(strings.Fields(text), " "))))
	return int64(binary.BigEndian.Uint64(sum[:8]))
}

// Template — тексти, спільні для більшості сторінок одного сайту.
type Template map[int64]struct{}

// OwnText рахує слова та підпис лише власного тексту сторінки в обраній ділянці.
func (t Template) OwnText(p *PageText, region uint8, source, language string, complete bool) (words int, signature *Signature) {
	collector := NewCollector()
	collector.sketch = newSketchBuilder()
	for _, block := range p.Blocks {
		if block.Regions&region == 0 {
			continue
		}
		if _, common := t[BlockHash(block.Text)]; common {
			continue
		}
		words += countWords(block.Text)
		collector.Write([]byte(block.Text))
		collector.Boundary()
	}
	return words, collector.Result(source, language, complete && !p.Overflow)
}

func countWords(text string) (words int) {
	inWord := false
	for _, r := range text {
		letter := unicode.IsLetter(r) || unicode.IsNumber(r)
		if unicode.IsSpace(r) {
			inWord = false
		} else if letter && !inWord {
			inWord = true
			words++
		}
	}
	return words
}

// TemplateLearner визначає шаблон за першими сторінками обходу.
type TemplateLearner struct {
	pages  int
	counts map[int64]int
}

func NewTemplateLearner() *TemplateLearner {
	return &TemplateLearner{counts: map[int64]int{}}
}

func (l *TemplateLearner) Add(p *PageText) {
	l.pages++
	seen := map[int64]struct{}{}
	for _, block := range p.Blocks {
		hash := BlockHash(block.Text)
		if _, repeated := seen[hash]; !repeated {
			seen[hash] = struct{}{}
			l.counts[hash]++
		}
	}
}

func (l *TemplateLearner) Pages() int { return l.pages }

// Template повертає nil, якщо вибірка замала для висновку.
func (l *TemplateLearner) Template() Template {
	if l.pages < MinTemplateSample {
		return nil
	}
	template := Template{}
	for hash, count := range l.counts {
		if count*100 >= l.pages*templateSharePercent && len(template) < maxTemplateBlocks {
			template[hash] = struct{}{}
		}
	}
	return template
}

func (t Template) Hashes() []int64 {
	hashes := make([]int64, 0, len(t))
	for hash := range t {
		hashes = append(hashes, hash)
	}
	return hashes
}

func TemplateFromHashes(hashes []int64) Template {
	template := make(Template, len(hashes))
	for _, hash := range hashes {
		template[hash] = struct{}{}
	}
	return template
}
