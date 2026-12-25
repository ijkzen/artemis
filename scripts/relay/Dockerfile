# Static artemis-relay container: pure-Go CGO_ENABLED=0 binary, no shell or libc.
FROM scratch

COPY artemis-relay /usr/local/bin/artemis-relay

USER 10001:10001
WORKDIR /app

EXPOSE 8789

ENTRYPOINT ["/usr/local/bin/artemis-relay"]
CMD ["--config", "/etc/artemis-relay/artemis-relay.jsonc"]
