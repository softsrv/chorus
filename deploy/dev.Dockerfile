# Dev-only image for the `app` service in docker-compose.yml: Go toolchain + air.
# The source tree is bind-mounted at /src, so nothing is copied in here.
FROM golang:1.27.5-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa

RUN go install github.com/air-verse/air@v1.67.4

WORKDIR /src
CMD ["air"]
