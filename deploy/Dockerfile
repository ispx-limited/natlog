# Build from the repository root: docker build -f deploy/Dockerfile .
FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /natlog ./cmd/natlog

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /natlog /usr/local/bin/natlog
COPY LICENSE NOTICE /usr/share/doc/natlog/
USER nonroot
VOLUME /var/lib/natlog/spool
EXPOSE 1514/udp 1514/tcp 8080 9100
ENTRYPOINT ["/usr/local/bin/natlog"]
CMD ["run", "-config", "/etc/natlog/natlog.yml"]
