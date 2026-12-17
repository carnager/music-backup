FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod VERSION *.go ./
COPY web/ web/
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /music-backup .

FROM alpine:3.24
RUN apk add --no-cache ca-certificates ffmpeg openssh-client restic tzdata \
    && addgroup -g 1000 backupapp && adduser -D -u 1000 -G backupapp -h /data backupapp
COPY --from=build /music-backup /usr/local/bin/music-backup
ENV HOME=/data MUSIC=/music LISTEN=:8098 SCHEDULE=builtin RESTORE_DIR=/data/restore
USER 1000:1000
EXPOSE 8098
ENTRYPOINT ["music-backup"]
CMD ["serve"]
