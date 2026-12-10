#!/bin/bash -e

: ${SOURCE?= required}
: ${KIND_CLUSTER_NAME?= required}

if [[ "$SOURCE" == https://* ]]; then
    MANIFESTS=$(curl -Ls $SOURCE)
elif [[ "$SOURCE" == file://* ]]; then
    MANIFESTS="$(cat "${SOURCE/file:\/\//""}")"
else
    MANIFESTS="$(eval "$SOURCE")"
fi

for img in `echo "${MANIFESTS}" | grep 'image: ' | sed 's/.*image://' | uniq | tr -d \"`; do
    docker pull ${img}
	# Loading can fail with "content digest ... not found" when the Docker host
	# uses the containerd image store and the image index references platforms
	# that were not pulled. The node can pull the image itself, so don't fail.
	kind load docker-image --name=${KIND_CLUSTER_NAME} ${img} || \
		echo "WARNING: failed to preload ${img} into kind; the cluster will pull it directly"
done
