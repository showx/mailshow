FROM node:22-bookworm AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/index.html web/vite.config.js ./
COPY web/src/ ./src/
RUN npm run build

FROM golang:1.26-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 go build -o /out/mailshow ./cmd/mailshow

FROM debian:bookworm-slim
RUN apt-get update \
  && apt-get install -y --no-install-recommends ca-certificates curl \
  && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/mailshow /usr/local/bin/mailshow
COPY --from=web /src/web/dist /opt/mailshow/web/dist
WORKDIR /var/lib/mailshow
EXPOSE 8080 25 587
ENTRYPOINT ["mailshow"]
CMD ["-config", "/etc/mailshow/config.yaml"]
