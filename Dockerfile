FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /sinkhole .

FROM alpine:3.20
RUN apk add --no-cache ca-certificates
COPY --from=build /sinkhole /sinkhole
VOLUME /data
EXPOSE 8053/udp 8053/tcp 9090/tcp
ENTRYPOINT ["/sinkhole"]
CMD ["--listen=0.0.0.0:8053", "--metrics-listen=0.0.0.0:9090", "--list-cache=/data/blocklist.cache", "--allowlist=/data/allowlist.txt"]
