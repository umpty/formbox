#!/usr/bin/env bash
set -euo pipefail

if [ "${2:-}" != inside ]; then
	case "${1:-}" in
	postfix | exim) ;;
	*)
		echo "usage: mail-server.sh postfix|exim" >&2
		exit 2
		;;
	esac
	exec docker run --rm --cpus 2 --memory 2g --hostname localhost --volume "$(cd "$(dirname "$0")/.." && pwd):/project:ro" \
		golang:1.27-trixie /project/scripts/mail-server.sh "$1" inside
fi

export DEBIAN_FRONTEND=noninteractive
useradd --create-home ann
directory=/srv/mail
mkdir "$directory"
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj /CN=localhost -addext subjectAltName=DNS:localhost \
	-keyout "$directory/key.pem" -out "$directory/cert.pem" 2> /dev/null
apt-get update -qq > /dev/null

postfix() {
	apt-get install -qq -y postfix sasl2-bin libsasl2-modules > /dev/null 2>&1
	printf 'pwcheck_method: auxprop\nauxprop_plugin: sasldb\nmech_list: PLAIN LOGIN\n' > /etc/postfix/sasl/smtpd.conf
	echo geheim | saslpasswd2 -p -c -u localhost ann
	chmod 644 /etc/sasldb2
	postconf -e myhostname=localhost mydestination=localhost mynetworks=192.0.2.0/24 inet_interfaces=loopback-only maillog_file=/var/log/postfix.log \
		smtpd_tls_cert_file="$directory/cert.pem" smtpd_tls_key_file="$directory/key.pem" smtpd_sasl_local_domain=localhost smtpd_tls_auth_only=yes \
		smtpd_relay_restrictions=permit_sasl_authenticated,reject_unauth_destination
	postconf -M 2525/inet="2525 inet n - n - - smtpd" 2587/inet="2587 inet n - n - - smtpd" 2465/inet="2465 inet n - n - - smtpd"
	postconf -P 2525/inet/smtpd_tls_security_level=none 2587/inet/smtpd_tls_security_level=encrypt 2587/inet/smtpd_sasl_auth_enable=yes \
		2465/inet/smtpd_tls_wrappermode=yes 2465/inet/smtpd_sasl_auth_enable=yes
	command postfix start > /dev/null
	ln -s /var/mail/ann "$directory/mailbox"
	ln -s /var/log/postfix.log "$directory/log"
	postconf mail_version
}

exim() {
	apt-get install -qq -y exim4-daemon-heavy > /dev/null 2>&1
	chown Debian-exim "$directory/key.pem"
	cat > /etc/exim4/exim4.conf <<- 'END'
		primary_hostname = localhost
		domainlist local_domains = localhost
		daemon_smtp_ports = 2525 : 2587 : 2465
		tls_on_connect_ports = 2465
		tls_advertise_hosts = ${if eq{$received_port}{2587}{*}}
		tls_certificate = /srv/mail/cert.pem
		tls_privatekey = /srv/mail/key.pem
		auth_advertise_hosts = ${if def:tls_in_cipher{*}}
		acl_smtp_rcpt = rcpt
		acl_smtp_data = accept
		log_file_path = /var/log/exim4/%slog
		begin acl
		rcpt:
		  accept authenticated = *
		  accept domains = +local_domains
		  deny message = relay not permitted
		begin routers
		local:
		  driver = accept
		  domains = +local_domains
		  check_local_user
		  transport = file
		begin transports
		file:
		  driver = appendfile
		  file = /var/mail/$local_part_data
		  group = mail
		  mode = 0660
		begin authenticators
		plain:
		  driver = plaintext
		  public_name = PLAIN
		  server_condition = ${if and{{eq{$auth2}{ann}}{eq{$auth3}{geheim}}}}
		  server_set_id = $auth2
	END
	exim4 -bdf -q1m &
	ln -s /var/mail/ann "$directory/mailbox"
	ln -s /var/log/exim4/mainlog "$directory/log"
	exim4 -bV | sed -n 1p
	until grep -qs "daemon started" /var/log/exim4/mainlog; do sleep 0.1; done
}

"$1"
cd /project
if ! FORMBOX_MAIL_SERVER=$directory GOFLAGS=-buildvcs=false go test -count=1 -v -run RealServer ./internal/mail; then
	tail -40 "$directory/log"
	exit 1
fi
