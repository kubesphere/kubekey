DOCKER_PLATFORM?=linux/arm64
DOCKER_BUILD_IMAGES?=false
IMAGENAMESPACE?=hub.kubesphere.com.cn/harbor
VERSION?=v2.15.5
BASEIMAGENAMESPACE?=hub.kubesphere.com.cn/harbor
SAVEIMAGENAMESPACE?=goharbor
BASEIMAGETAG?=v2.15.5
NPM_REGISTRY?=https://registry.npmmirror.com


.PHONY: build
build:
	if [ ! -d '_source' ];then \
	  mkdir _source; \
	  git clone -b $(VERSION) https://github.com/goharbor/harbor.git _source/; \
	  cd _source/ && git apply --ignore-space-change ../build_$(VERSION).patch; \
	fi
	# Self-contained offline package: images saved into the tar use SAVEIMAGENAMESPACE (goharbor, i.e. docker.io/goharbor).
	# Images are pulled from IMAGENAMESPACE (hub.kubesphere.com.cn/harbor) and re-tagged to goharbor before being saved.
	# The prepare container image must also align with SAVEIMAGENAMESPACE; otherwise, during an offline deploy, prepare would
	# try to pull from the hub while only docker.io/goharbor exists locally.
	# This alignment is handled in build_v2.15.5.patch's update_prepare_version (uses $(SAVEIMAGENAMESPACE)); no sed needed here.
	cd _source && make package_offline SAVEIMAGENAMESPACE=$(SAVEIMAGENAMESPACE) VERSIONTAG=$(VERSION) PKGVERSIONTAG=$(VERSION) BASEIMAGENAMESPACE=$(BASEIMAGENAMESPACE) IMAGENAMESPACE=$(IMAGENAMESPACE) BASEIMAGETAG=$(BASEIMAGETAG) DOCKER_PLATFORM=$(DOCKER_PLATFORM) DOCKER_BUILD_IMAGES=$(DOCKER_BUILD_IMAGES) TRIVYFLAG=true EXPORTERFLAG=true NPM_REGISTRY=$(NPM_REGISTRY)
	mv _source/harbor-offline-installer*.tgz . && rm -rf _source/
