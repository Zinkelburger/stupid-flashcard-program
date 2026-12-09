# node2 is the server the tasks on node1 talk to: NFS, NTP, web and a
# small package repository.
set -euo pipefail

echo "== node2: second lab network"
nmcli con add type ethernet ifname eth2 con-name backend \
  ipv4.method manual ipv4.addresses 10.10.10.11/24 ipv4.never-default yes \
  ipv6.method manual ipv6.addresses fd00:10::11/64 ipv6.never-default yes \
  connection.autoconnect yes >/dev/null

echo "== node2: NFS exports"
for i in 1 2 3; do
  useradd -u $((3000 + i)) -M -d /rhome/remoteuser$i remoteuser$i
  echo "remoteuser$i:flectrag" | chpasswd
  install -d -m 700 -o remoteuser$i -g remoteuser$i /exports/home/remoteuser$i
  echo "home of remoteuser$i, served by node2" > /exports/home/remoteuser$i/README
  chown remoteuser$i: /exports/home/remoteuser$i/README
done
install -d -m 755 /exports/data /exports/shares/docs /exports/shares/tools /exports/shares/media
echo "read-only reference data from node2" > /exports/data/README
seq 1 500 > /exports/data/numbers.txt
for s in docs tools media; do echo "share $s on node2" > /exports/shares/$s/README; done
chmod 1777 /exports/shares/*
cat > /etc/exports <<EXPORTS
/exports/home   172.25.250.0/24(rw,sync,no_root_squash)
/exports/data   172.25.250.0/24(ro,sync)
/exports/shares 172.25.250.0/24(rw,sync)
EXPORTS
systemctl enable --now nfs-server

echo "== node2: time server"
cat >> /etc/chrony.conf <<CHRONY

# RHCSA lab: serve time to the lab network even when not synchronised.
allow 172.25.250.0/24
local stratum 8
CHRONY
systemctl restart chronyd

echo "== node2: web server and package repository"
dnf -y -q install httpd rpm-build createrepo_c
echo "node2 web server" > /var/www/html/index.html
mkdir -p /root/rpmbuild/SPECS /var/www/html/repo
cat > /root/rpmbuild/SPECS/lab-hello.spec <<'SPEC'
Name:           lab-hello
Version:        1.0
Release:        1
Summary:        Practice package for the RHCSA lab
License:        MIT
BuildArch:      noarch

%description
A tiny package that only exists in the lab repository on node2.

%install
mkdir -p %{buildroot}/usr/bin
printf '#!/bin/sh\necho "hello from the lab repository"\n' > %{buildroot}/usr/bin/lab-hello
chmod 755 %{buildroot}/usr/bin/lab-hello

%files
/usr/bin/lab-hello
SPEC
rpmbuild -bb /root/rpmbuild/SPECS/lab-hello.spec >/dev/null 2>&1
cp /root/rpmbuild/RPMS/noarch/lab-hello-*.rpm /var/www/html/repo/
createrepo_c -q /var/www/html/repo
restorecon -R /var/www/html
systemctl enable --now httpd

echo "== node2: firewall"
firewall-cmd -q --permanent --add-service={nfs,mountd,rpc-bind,ntp,http}
firewall-cmd -q --reload
sync
