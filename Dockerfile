FROM golang:1.27.5-alpine AS source
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal

FROM source AS build
ENV CGO_ENABLED=0 GOMAXPROCS=2 GOMEMLIMIT=768MiB
RUN go build -tags=nomsgpack -trimpath -o /out/tomato ./cmd/tomato

FROM alpine:3.22.2
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/tomato /usr/local/bin/tomato
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/tomato"]
