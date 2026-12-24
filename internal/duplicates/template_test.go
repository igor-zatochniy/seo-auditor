package duplicates

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
)

const mainRegion = uint8(1)

func phraseText(seed, from, to int) string {
	words := make([]string, 0, to-from)
	for i := from; i < to; i++ {
		words = append(words, fmt.Sprintf("s%dw%d", seed, i))
	}
	return strings.Join(words, " ")
}

func pageOf(blocks ...string) *PageText {
	p := &PageText{}
	for _, block := range blocks {
		p.Write([]byte(block), mainRegion)
		p.Boundary()
	}
	return p
}

func TestTemplateKeepsOnlyOwnText(t *testing.T) {
	menu, footer := phraseText(900, 0, 300), phraseText(901, 0, 200)
	learner := NewTemplateLearner()
	pages := []*PageText{}
	for i := range 10 {
		p := pageOf(menu, phraseText(i, 0, 40), footer)
		pages = append(pages, p)
		learner.Add(p)
	}
	template := learner.Template()
	if len(template) != 2 {
		t.Fatalf("спільними мають бути лише меню й підвал: %d", len(template))
	}
	restored := TemplateFromHashes(template.Hashes())
	words, signature := restored.OwnText(pages[3], mainRegion, "body", "uk", true)
	if words != 40 || signature.Words != 40 || !signature.Complete {
		t.Fatalf("власний текст визначено неправильно: %d %+v", words, signature)
	}
	if words, _ := restored.OwnText(pages[3], 2, "body", "uk", true); words != 0 {
		t.Fatalf("текст поза обраною ділянкою враховано: %d", words)
	}
}

func TestTemplateNeedsEnoughPages(t *testing.T) {
	learner := NewTemplateLearner()
	for range MinTemplateSample - 1 {
		learner.Add(pageOf("однаковий текст"))
	}
	if learner.Template() != nil {
		t.Fatal("на кількох сторінках шаблон не відрізнити від справжніх дублів")
	}
}

func TestMinHashEstimatesSharedText(t *testing.T) {
	sign := func(text string) *sketch {
		_, s := Template{}.OwnText(pageOf(text), mainRegion, "body", "", true)
		decoded, ok := decodeSketch(s.MinHash)
		if !ok {
			t.Fatal("підпис без MinHash")
		}
		return decoded
	}
	base := sign(phraseText(1, 0, 1000))
	for _, shared := range []int{0, 500, 750, 950, 1000} {
		other := sign(strings.TrimSpace(phraseText(1, 0, shared) + " " + phraseText(2, shared, 1000)))
		same := math.Max(0, float64(shared-4))
		want := 100 * same / (2*996 - same)
		if got := float64(base.similarity(other)); math.Abs(got-want) > 6 {
			t.Fatalf("спільних слів %d: очікується близько %.0f%%, отримано %.0f%%", shared, want, got)
		}
	}
}

func TestSimilarOwnTextFormsGroupWithPercent(t *testing.T) {
	detector := NewDetector()
	add := func(id int64, text string, exactOnly bool) {
		_, signature := Template{}.OwnText(pageOf(text), mainRegion, "body", "uk", true)
		detector.Add(Document{TargetID: id, Signature: signature, Page: uint64(id), ExactOnly: exactOnly})
	}
	add(1, phraseText(1, 0, 600), false)
	add(2, phraseText(1, 0, 590)+" "+phraseText(5, 0, 10), false)
	add(3, phraseText(1, 0, 480)+" "+phraseText(6, 0, 120), false)
	add(4, phraseText(8, 0, 90), true)
	add(5, phraseText(8, 0, 90), true)
	add(6, phraseText(8, 0, 89)+" інше", true)
	summary, clusters, err := detector.Analyze(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(clusters) != 2 || summary.NearClusters != 1 || summary.ExactClusters != 1 {
		t.Fatalf("групи: %+v, підсумок: %+v", clusters, summary)
	}
	near, exact := clusters[0], clusters[1]
	if near.Kind != "near" || fmt.Sprint(near.TargetIDs) != "[1 2]" || near.Similarity < NearSimilarity || near.Similarity > 100 {
		t.Fatalf("схожі сторінки: %+v", near)
	}
	if exact.Kind != "exact" || fmt.Sprint(exact.TargetIDs) != "[4 5]" {
		t.Fatalf("сторінки без власного тексту порівнюються лише точно: %+v", exact)
	}
}

func TestLanguageVersionsAreRegionalOnlyWhenLinked(t *testing.T) {
	analyze := func(alternate uint64) string {
		detector := NewDetector()
		for id := range uint64(2) {
			_, signature := Template{}.OwnText(pageOf(phraseText(1, 0, 200)), mainRegion, "body", "en", true)
			d := Document{TargetID: int64(id + 1), Signature: signature, Page: id + 1}
			if id == 0 {
				d.Alternates = []uint64{1, alternate}
			}
			detector.Add(d)
		}
		_, clusters, err := detector.Analyze(context.Background())
		if err != nil || len(clusters) != 1 {
			t.Fatal(clusters, err)
		}
		return clusters[0].Context
	}
	if got := analyze(2); got != "regional_review" {
		t.Fatal(got)
	}
	// Hreflang на іншомовний сайт не пояснює, чому дві сторінки однакові між собою.
	if got := analyze(77); got != "technical_candidate" {
		t.Fatal(got)
	}
}
