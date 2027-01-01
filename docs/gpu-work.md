# Models and GPU jobs

A GPU can be given to a machine ([GPU pools](features.md)). A card the host keeps for itself can do two other things, both under **Datacenter → Models and GPU jobs**.

Nothing is installed on the host for either: VirtoMir gives a container the card's device nodes and the libraries of the driver that is already there. It needs Docker or Podman (or containerd with nerdctl), and for a card:

- NVIDIA: NVIDIA's own driver. The container toolkit is not needed.
- AMD: the `amdgpu` driver with `/dev/kfd`.

Cards that are set aside for machines (`vfio-pci`), that a machine has, or that are split into parts (MIG) are not used.

## Language models

**Set up** downloads [Ollama](https://ollama.com) (about 5 GB) and runs it in a container. Pick a model from the list: VirtoMir says which fit your card, which run partly on the processor, and which are too large. Any other model of Ollama's library can be entered by name.

Programs that can use OpenAI's API can use it:

- Address: `https://<host>:8420/api/v1/models/v1` (shown on the page)
- Key: **Make a key**. It can ask the models and do nothing else.

```sh
curl https://host:8420/api/v1/models/v1/chat/completions \
  -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -d '{"model": "qwen3:8b", "messages": [{"role": "user", "content": "Hello"}]}'
```

`chat/completions`, `completions`, `responses`, `embeddings` and `models` are passed on. Ollama itself listens on the host's own address only, so everybody comes through VirtoMir's sign-in. Questions are not written to the activity log.

A model is loaded when somebody asks for it, and leaves the card some minutes after the last question.

## Jobs that wait for a card

A job is a container that needs one or more GPUs: an image, a command, and a folder that stays. It starts when enough cards are free.

- Urgent jobs go first (only admins can say so). Then whoever has the fewest jobs running, then who asked first.
- The job at the front is not overtaken. Otherwise a job for two cards would wait for ever behind small ones.
- While a job runs, its card counts as used in the GPU pools, so no machine is given it.
- The model server can make room: it stops while a job has its card, and comes back.
- In a cluster, VirtoMir puts a job on the host that can start it first.

The folder is a volume, mounted at `/data`. Jobs that name the same folder share it. The output of the last 100 jobs is kept.

Operators can start jobs. A job has no access to folders of the host, cannot gain privileges, and is limited to 4096 processes. On hosts with SELinux its container runs without a label of its own, because labelled containers may not open GPUs.

## What was tried

An NVIDIA card with Podman on Fedora 44. AMD cards, Docker, containerd, several cards in one job and jobs across a cluster were only tested with stand-ins.
