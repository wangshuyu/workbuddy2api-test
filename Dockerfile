FROM golang:1.26.10 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /wblite ./cmd/lite

FROM scratch
COPY --chown=65532:65532 LICENSE /data/runtime/LICENSE
COPY --from=build /wblite /wblite
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
ENV DATA_DIR=/data/runtime TMPDIR=/data/runtime LISTEN=0.0.0.0:7864
USER 65532:65532
EXPOSE 7864
ENTRYPOINT ["/wblite"]
