# Fedora Copr "make srpm" method: Copr calls this with outdir=<dir> (see packaging/copr/).
srpm:
	dnf -y install git rpm-build
	git config --global --add safe.directory "$(CURDIR)"
	sh packaging/copr/make-srpm.sh $(outdir)
