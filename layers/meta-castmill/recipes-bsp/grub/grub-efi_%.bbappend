# Modules used by castmill-grub.cfg (A/B selection): regexp to find the boot
# disk, probe to read the slot's partition UUID, loadenv for grubenv; sleep
# and reboot to leave a slot that can't be booted (configfile, built in by
# default, provides source).
GRUB_BUILDIN:append = " regexp probe loadenv echo test sleep reboot"
