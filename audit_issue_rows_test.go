package main

import "testing"

func TestFailureReasonIsReadable(t *testing.T) {
	for message, want := range map[string]string{
		`worker 5 network request failed for https://shop.example/a: Get "https://shop.example/a": dial tcp: lookup shop.example: no such host`: "Такого домену не існує",
		`worker 5 network request failed for https://shop.example/a: Get "https://shop.example/a": context deadline exceeded`:                   "Сервер не відповів вчасно",
		`worker 5 cannot parse HTML for https://shop.example/a: tokenize HTML: context deadline exceeded`:                                       "Сервер почав віддавати сторінку, але не віддав її до кінця: сервер не відповів вчасно",
		`response_parse_failed: worker 5 cannot parse HTML for https://shop.example/a: HTML body exceeds limit`:                                 "HTML body exceeds limit",
		`worker 5 cannot verify robots.txt for https://shop.example/a: unexpected EOF`:                                                          "robots.txt: сервер розірвав з'єднання",
		`bot_challenge: Cloudflare`:          "Захист сайту показав аудитору перевірку на робота замість сторінки",
		`internal_error: page task panicked`: "internal_error: page task panicked",
		"":                                   "",
	} {
		if got := failureReason(message); got != want {
			t.Errorf("%s:\n got %q\nwant %q", message, got, want)
		}
	}
}
