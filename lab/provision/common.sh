# Runs once on each node while the base image is built.
# NODE, IDX and IP are set by the lab before this script.
set -euo pipefail

echo "== packages"
dnf -y -q install firewalld lvm2 at policycoreutils-python-utils setroubleshoot-server \
  bash-completion vim-enhanced bzip2 man-pages NetworkManager-config-server \
  tar zip unzip rsync wget bind-utils python3 cronie rsyslog sudo psmisc parted \
  dosfstools nfs-utils chrony tuned flatpak
dnf -y -q --setopt=strict=0 install tmux nano lsof tree gdisk words || true
# Packages that tasks ask you to install: keep them in the cache so the
# install is quick.
dnf -y -q --setopt=keepcache=1 install --downloadonly httpd autofs zsh mdadm >/dev/null || true
sed -i '/^keepcache=/d' /etc/dnf/dnf.conf
echo "keepcache=1" >> /etc/dnf/dnf.conf

echo "== identity"
hostnamectl set-hostname "$NODE.lab.example.com"
echo "root:redhat" | chpasswd
cat >> /etc/hosts <<HOSTS
172.25.250.10 node1.lab.example.com node1
172.25.250.11 node2.lab.example.com node2
HOSTS

echo "== sshd"
rm -f /etc/ssh/sshd_config.d/50-cloud-init.conf
echo "PermitRootLogin yes" > /etc/ssh/sshd_config.d/01-permitrootlogin.conf
chmod 600 /etc/ssh/sshd_config.d/01-permitrootlogin.conf

echo "== grader access (separate sshd on port 61022, untouched by tasks)"
install -d -m 700 /etc/lab-agent
ssh-keygen -q -t ed25519 -N '' -f /etc/lab-agent/host_key
install -m 600 /root/.ssh/authorized_keys /etc/lab-agent/authorized_keys
cat > /etc/lab-agent/sshd_config <<CONF
Port 61022
AddressFamily inet
HostKey /etc/lab-agent/host_key
AuthorizedKeysFile /etc/lab-agent/authorized_keys
PidFile /run/lab-agent.pid
PermitRootLogin prohibit-password
PasswordAuthentication no
KbdInteractiveAuthentication no
UsePAM yes
PAMServiceName lab-agent
StrictModes no
AllowUsers root
CONF
# Its own PAM rules: the grader still gets in when a task locks root,
# expires passwords or blocks logins.
cat > /etc/pam.d/lab-agent <<PAM
auth     required pam_permit.so
account  required pam_permit.so
password required pam_deny.so
session  required pam_permit.so
PAM
semanage port -a -t ssh_port_t -p tcp 61022
cat > /etc/systemd/system/lab-agent.service <<UNIT
[Unit]
Description=RHCSA lab grader access (leave this alone)
After=network.target

[Service]
ExecStart=/usr/sbin/sshd -D -e -f /etc/lab-agent/sshd_config
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl enable --now lab-agent.service

echo "== boot menu on the serial console"
sed -i -e 's/^GRUB_TIMEOUT=.*/GRUB_TIMEOUT=5/' \
       -e 's/^GRUB_TERMINAL_OUTPUT=.*/GRUB_TERMINAL="serial console"/' /etc/default/grub
grep -q '^GRUB_SERIAL_COMMAND' /etc/default/grub || \
  echo 'GRUB_SERIAL_COMMAND="serial --unit=0 --speed=115200"' >> /etc/default/grub
grub2-mkconfig -o /boot/grub2/grub.cfg >/dev/null 2>&1
grub2-editenv - unset menu_auto_hide

echo "== network"
nmcli con mod "cloud-init eth0" connection.id mgmt connection.zone trusted
nmcli con add type ethernet ifname eth1 con-name lab \
  ipv4.method manual ipv4.addresses "$IP/24" ipv4.never-default yes \
  ipv6.method link-local connection.autoconnect yes >/dev/null
systemctl enable --now firewalld atd
firewall-cmd -q --permanent --zone=trusted --change-interface=eth0 || true
firewall-cmd -q --reload
# NetworkManager applies connection.zone at the next activation; move the
# interface now as well so the grader port is reachable in this boot.
firewall-cmd -q --zone=trusted --change-interface=eth0

echo "== done with cloud-init"
touch /etc/cloud/cloud-init.disabled
dnf -q makecache >/dev/null || true
sync
