# syntax=docker/dockerfile:1.7@sha256:a57df69d0ea827fb7266491f2813635de6f17269be881f696fbfdf2d83dda33e

FROM golang:1.26.12-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS builder

WORKDIR /src

COPY go.mod go.sum ./
COPY third_party/chromedp ./third_party/chromedp
RUN go mod download

COPY . .

RUN --mount=type=cache,target=/root/.cache/go-build \
    GOMAXPROCS=2 GOMEMLIMIT=256MiB CGO_ENABLED=0 GOOS=linux \
    go build -p=1 -tags timetzdata -trimpath -ldflags="-s -w" -o /out/seo-auditor .

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

# Базовий образ закріплено за digest, тому його пакети застарівають: спочатку
# ставимо всі виправлення з цієї гілки Alpine. Далі вказано мінімальні версії, а не
# точні: Alpine видаляє старі ревізії, і точна версія ламає нову збірку.
RUN apk upgrade --no-cache && \
    apk add --no-cache --upgrade \
        'busybox>=1.37.0-r35' \
        'musl>=1.2.6-r3' \
        'musl-utils>=1.2.6-r3' \
        'zlib>=1.4-r0' \
        'libcrypto3>=3.5.9-r0' \
        'libssl3>=3.5.9-r0' && \
    addgroup -S -g 10001 app && \
    adduser -S -D -H -u 10001 -G app app && \
    mkdir -p /app/reports && \
    chown 10001:10001 /app/reports

WORKDIR /app

COPY --from=builder /out/seo-auditor ./seo-auditor
COPY LICENSE /usr/share/licenses/seo-auditor/LICENSE
COPY third_party/chromedp/LICENSE /usr/share/licenses/seo-auditor/chromedp-LICENSE
COPY internal/seo/fonts/LICENSE /usr/share/licenses/seo-auditor/LiberationSans-LICENSE
COPY internal/clientreport/fonts/LICENSE.txt /usr/share/licenses/seo-auditor/IBMPlex-LICENSE
COPY internal/render/vendor/web-vitals.LICENSE /usr/share/licenses/seo-auditor/web-vitals-LICENSE

USER 10001:10001

ENTRYPOINT ["/app/seo-auditor"]
