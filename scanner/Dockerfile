# Refresh the approved digest (including its bundled signatures) before expiry.
FROM clamav/clamav:stable@sha256:46eb6eaa5c37f92e472b9347090a5bb09f6d2ed57a0fce36af0843ddea98eddd
RUN apk --no-cache upgrade
COPY clamd.conf /etc/clamav/desk.conf
COPY freshclam.conf /etc/clamav/desk-update.conf
COPY start.sh /start.sh
RUN chown clamav:clamav /var/lib/clamav
USER clamav
HEALTHCHECK NONE
ENTRYPOINT ["/bin/sh", "/start.sh"]
CMD []
