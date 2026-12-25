package seo

import (
	"strings"
	"testing"
)

func TestArticleIsContentOnlyWhenItHoldsThePage(t *testing.T) {
	text := strings.Repeat("власний текст сторінки ", 60)
	for name, test := range map[string]struct{ html, source string }{
		"стаття з H1":            {`<div>Меню</div><article><h1>Стаття</h1><p>` + text + `</p></article>`, "article"},
		"стаття і картки":        {`<article><h1>Стаття</h1><p>` + text + `</p></article><article><h2>Анонс</h2></article>`, "article"},
		"H1 над статтею":         {`<div><h1>Стаття</h1></div><article><p>` + text + `</p></article>`, "article"},
		"картки під текстом":     {`<div><h1>Проєкт</h1><p>` + text + `</p></div><article>Анонс 1</article><article>Анонс 2</article>`, "body"},
		"одна картка":            {`<div><h1>Проєкт</h1><p>` + text + `</p></div><article>Анонс єдиної новини</article>`, "body"},
		"список карток із H1":    {`<article><h1>Перша</h1></article><article><h1>Друга</h1></article>`, "body"},
		"коментарі всередині":    {`<article><h1>Стаття</h1><p>` + text + `</p><article>Коментар</article></article>`, "article"},
		"main важливіший за все": {`<article><h1>Анонс</h1></article><main><p>` + text + `</p></main>`, "main"},
	} {
		if got := parseGEOTest(t, `<body>`+test.html+`</body>`).GEO.ContentSource; got != test.source {
			t.Errorf("%s: %s, очікується %s", name, got, test.source)
		}
	}
}
