# Dev-only image for the `app` service in docker-compose.yml: Go toolchain + air.
# The source tree is bind-mounted at /src, so nothing is copied in here.
FROM golang:1.27.5-alpine3.25@sha256:373193bcdbf03ded14f4fce730caddd5fd877bebf719d7829c50a75589e45c8d

RUN go install github.com/air-verse/air@v1.67.4

WORKDIR /src
CMD ["air"]
