# nyxd-cri

`nyxd-cri` serves the Kubernetes Container Runtime Interface (`runtime.v1`) on a
Unix socket and carries calls out through nyxd's control API. It is a separate
Go module: gRPC and protobuf are dependencies of this binary, not of `nyxd`.

It cannot run pods. It implements the image service and reports the node as not
ready (`NetworkReady=false`), so a kubelet pointed at it schedules nothing.

| Service | Calls |
|---------|-------|
| `RuntimeService` | `Version`, `Status` |
| `ImageService` | `ListImages`, `ImageStatus`, `PullImage`, `RemoveImage`, `ImageFsInfo` |

Every other call returns `Unimplemented`.

## Build and run

From the repository root:

```sh
make build-cri test-cri
sudo bin/nyxd-cri -listen /run/nyxd/cri.sock -nyxd /run/nyxd/nyxd.sock
sudo crictl -r unix:///run/nyxd/cri.sock -i unix:///run/nyxd/cri.sock images
```

The daemon has to support `GET /v1/images?details=1`. `-debug` logs every call,
without its parameters: they can hold registry credentials.

## Behavior

- The socket has mode 0600. Whoever can connect controls the images on the node.
- An image ID is its config digest. Removing an ID removes every reference to
  the image; removing a name removes that reference.
- For `name:tag@digest`, the digest decides, as in nyxd.
- Registry logins are a username and password. Identity and registry tokens are
  refused. A login for another registry than the image's is not sent.
- `ImageFsInfo` is measured at most once a minute, and again after a pull or a
  removal.
- `RuntimeReady` is false when nyxd is unreachable, runs rootless, or the host
  has no cgroup v2.
