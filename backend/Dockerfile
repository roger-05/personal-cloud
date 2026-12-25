# syntax=docker/dockerfile:1
FROM golang:1.24-alpine AS build
WORKDIR /src
ARG VERSION=1.3.0
COPY . .


RUN go mod download \
 && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION:-dev}" -o /out/server ./cmd/server \
 && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/pcctl ./cmd/pcctl

FROM alpine:3.20
RUN adduser -S -u 10001 app
COPY --from=build /out/server /usr/local/bin/server
COPY --from=build /out/pcctl /usr/local/bin/pcctl
USER app
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/server"]
