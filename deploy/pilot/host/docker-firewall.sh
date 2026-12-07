#!/bin/sh
# Docker bypasses UFW INPUT for published ports. Permit public web ports only.
set -eu
interface=$(ip -o route show default | awk '$1 == "default" {print $5; exit}')
case "$interface" in ''|*[!a-zA-Z0-9_.:-]*) echo 'Cannot determine public interface' >&2; exit 1 ;; esac
iptables -w -N DOCKER-USER 2>/dev/null || true
iptables -w -C FORWARD -j DOCKER-USER 2>/dev/null || iptables -w -I FORWARD 1 -j DOCKER-USER
iptables-restore --wait --noflush <<RULES
*filter
:MARSHRUTKA-INGRESS - [0:0]
-F MARSHRUTKA-INGRESS
-A MARSHRUTKA-INGRESS -m conntrack --ctstate ESTABLISHED,RELATED -j RETURN
-A MARSHRUTKA-INGRESS -i $interface -p tcp -m conntrack --ctorigdstport 80 -j RETURN
-A MARSHRUTKA-INGRESS -i $interface -p tcp -m conntrack --ctorigdstport 443 -j RETURN
-A MARSHRUTKA-INGRESS -i $interface -j DROP
-A MARSHRUTKA-INGRESS -j RETURN
COMMIT
RULES
iptables -w -C DOCKER-USER -j MARSHRUTKA-INGRESS 2>/dev/null || iptables -w -I DOCKER-USER 1 -j MARSHRUTKA-INGRESS
