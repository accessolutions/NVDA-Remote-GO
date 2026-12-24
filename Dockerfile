FROM golang:1.27-alpine AS build

# Version shown by the server, for sources built outside a Git repository.
ARG VERSION=""

RUN apk add --no-cache ca-certificates git gcc musl-dev
RUN mkdir /app
WORKDIR /app
COPY . .
RUN ln -s /usr/bin/gcc /usr/bin/musl-gcc && VERSION="$VERSION" sh ./build-static.sh
FROM scratch

COPY --from=build /app/nvdaRemoteServer /nvdaRemoteServer
COPY --from=build /app/cert.pem /cert.pem
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt

# Administration password and history. Mount a named volume here: without the
# password, the server refuses every client.
VOLUME /data

EXPOSE 6837 443
CMD ["/nvdaRemoteServer", "-conf-read=false", "-cert-file", "/cert.pem", "-key-file", "/cert.pem", "-ws-address", ":443", "-admin-password-file", "/data/admin.hash", "-admin-data-file", "/data/admin-history.db"]
