# Multi-stage build: compile the registry-shim, ship a minimal image.
FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/registry-shim ./cmd/registry-shim
RUN CGO_ENABLED=0 go build -o /out/registry-shim ./cmd/registry-shim

FROM alpine:3.21
RUN adduser -D -u 10001 shim
COPY --from=build /out/registry-shim /usr/local/bin/registry-shim
USER 10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/registry-shim"]
