# syntax=docker/dockerfile:1

FROM golang:1.24-alpine3.23 AS build

WORKDIR /src

COPY . .
RUN go build -o /out/ip-lookup .

FROM alpine:3.23

COPY --from=build /out/ip-lookup /ip-lookup

EXPOSE 80

ENTRYPOINT ["/ip-lookup"]
