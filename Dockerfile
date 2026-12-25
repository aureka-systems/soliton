FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /folio ./cmd/folio

FROM alpine:3
RUN apk add --no-cache ca-certificates && adduser -D -u 10001 folio && install -d -o folio /srv/data /srv/out
COPY --from=build /folio /usr/local/bin/folio
COPY themes /srv/themes
ENV FOLIO_ROOT=/srv FOLIO_DATA=/srv/data FOLIO_OUT=/srv/out
USER folio
EXPOSE 8080
ENTRYPOINT ["folio"]
CMD ["serve"]
