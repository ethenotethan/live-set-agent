# The API server. Build from the backend/ folder: docker build -t live-set-agent backend
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /server ./cmd/server

FROM alpine:3.22
# ffmpeg decodes tracks so their tempo can be measured.
RUN apk add --no-cache ffmpeg ca-certificates && adduser -D -u 10001 app
USER app
COPY --from=build /server /server
ENV ENV=production ADDR=0.0.0.0:8080
EXPOSE 8080
ENTRYPOINT ["/server"]
