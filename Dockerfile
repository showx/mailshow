FROM node:22-bookworm AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm install
COPY web/ ./
RUN npm run build

FROM golang:1.21-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
RUN CGO_ENABLED=0 go build -o /out/mailshow ./cmd/mailshow

FROM debian:bookworm-slim
RUN apt-get update \
  && apt-get install -y --no-install-recommends ca-certificates \
  && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/mailshow /usr/local/bin/mailshow
COPY --from=build /src/web/dist /opt/mailshow/web/dist
WORKDIR /var/lib/mailshow
EXPOSE 8080 25 587
ENTRYPOINT ["mailshow", "-config", "/etc/mailshow/config.yaml"]
