# Builds the Chaos Carnival online server into a small image with nothing but the server binary.

FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/server /server
# HTTP API, host tunnel, game ports. With network_mode: host (see compose.yaml) these are informational.
EXPOSE 8080/tcp 7700/udp 7701-7720/udp
USER nonroot:nonroot
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s CMD ["/server", "healthcheck"]
ENTRYPOINT ["/server"]
