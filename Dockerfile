FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /edge-tts-api ./cmd/edge-tts

FROM alpine:3.22
RUN apk add --no-cache ca-certificates
COPY --from=build /edge-tts-api /usr/local/bin/edge-tts-api
VOLUME ["/data"]
ENV CONFIG_PATH=/data/config.yaml
EXPOSE 8080
ENTRYPOINT ["edge-tts-api"]
