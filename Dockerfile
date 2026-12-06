# Builds one binary per image: docker build --build-arg TARGET=api|worker .
ARG TARGET

FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGET
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/app ./cmd/${TARGET}

FROM alpine:3.21 AS base
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 app

FROM base AS runtime-api
USER app
COPY --from=build /out/app /app
ENTRYPOINT ["/app"]

# The worker decodes untrusted uploads with libvips (images) and ffmpeg (videos).
# VIPS_BLOCK_UNTRUSTED disables the loaders libvips flags as unsafe for untrusted input.
FROM base AS runtime-worker
RUN apk add --no-cache vips-tools vips-heif ffmpeg
ENV VIPS_BLOCK_UNTRUSTED=1
USER app
COPY --from=build /out/app /app
ENTRYPOINT ["/app"]

FROM runtime-${TARGET}
