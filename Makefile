SHELL := /bin/sh
EDITION ?= full
export VERSION EDITION MODULES WITHOUT
ifeq ($(origin OUT),command line)
export HM_SOURCE_OUT := $(OUT)
endif

.PHONY: all modules source release web agents server check clean
all: release

# One resolver owns the dependency graph and the files used by every toolchain.
modules source release web agents server check:
	@go run ./tools/hmbuild $@



clean:
	rm -rf dist
