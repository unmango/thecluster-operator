ARG GENERATOR

FROM docker.io/golang:1.27 AS builder
WORKDIR /piafake
COPY main.go .
RUN CGO_ENABLED=0 go build -o /usr/local/bin/piafake main.go && piafake -certs .

# The scripts pin PIA's CA through /src/ca.rsa.4096.crt.
FROM ${GENERATOR}
COPY --from=builder /usr/local/bin/piafake /usr/local/bin/piafake
COPY --from=builder /piafake /piafake
RUN cp /piafake/ca.crt /usr/local/share/ca-certificates/piafake.crt \
	&& update-ca-certificates \
	&& cp /piafake/ca.crt /src/ca.rsa.4096.crt
