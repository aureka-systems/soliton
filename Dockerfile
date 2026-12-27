FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /soliton ./cmd/soliton

FROM alpine:3
RUN apk add --no-cache ca-certificates && adduser -D -u 10001 soliton && install -d -o soliton /srv/data /srv/out
COPY --from=build /soliton /usr/local/bin/soliton
COPY themes /srv/themes
ENV SOLITON_ROOT=/srv SOLITON_DATA=/srv/data SOLITON_OUT=/srv/out
USER soliton
EXPOSE 8080
ENTRYPOINT ["soliton"]
CMD ["serve"]
