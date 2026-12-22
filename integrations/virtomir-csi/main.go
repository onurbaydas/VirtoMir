// Command virtomir-csi is the VirtoMir CSI driver: run with -controller once per cluster
// (with the VirtoMir URL and an API token) with -node on every node, and
// with -cloud (optional, once) for node zones and Services of type LoadBalancer.
package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/onurbaydas/virtomir/integrations/virtomir-csi/driver"
)

func main() {
	endpoint := flag.String("endpoint", "unix:///csi/csi.sock", "the CSI socket")
	controller := flag.Bool("controller", false, "serve the controller (volumes, attaching)")
	node := flag.Bool("node", false, "serve the node plugin (formatting, mounting)")
	cloud := flag.Bool("cloud", false, "run the cloud controller: node addresses and zones, load balancers")
	lbRange := flag.String("lb-range", cmp.Or(os.Getenv("VIRTOMIR_LB_RANGE"), driver.DefaultLBRange), "first-last of the addresses Services of type LoadBalancer get (cloud)")
	base := flag.String("url", os.Getenv("VIRTOMIR_URL"), "VirtoMir, e.g. https://hv1:8420 (controller)")
	tokenFile := flag.String("token-file", "/etc/virtomir/token", "file holding a VirtoMir API token of an admin (controller)")
	insecure := flag.Bool("insecure", os.Getenv("VIRTOMIR_INSECURE") == "true", "accept a self-signed VirtoMir certificate")
	nodeID := flag.String("node-id", "", "this node's machine UUID (default: the SMBIOS system UUID libvirt gives the machine)")
	version := flag.Bool("version", false, "print the version")
	flag.Parse()
	if *version {
		fmt.Println(driver.Version)
		return
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if !*controller && !*node && !*cloud {
		log.Error("say -controller, -node or both, or -cloud")
		os.Exit(2)
	}
	d := &driver.Driver{Log: log, Mounter: driver.ExecMounter{}, DevDir: "/dev/disk/by-id"}
	if *controller || *cloud {
		tok, err := os.ReadFile(*tokenFile)
		if err != nil {
			log.Error("API token", "err", err)
			os.Exit(1)
		}
		if d.API, err = driver.NewAPI(*base, strings.TrimSpace(string(tok)), *insecure); err != nil {
			log.Error("VirtoMir", "err", err)
			os.Exit(1)
		}
	}
	if *cloud {
		kube, err := driver.InCluster()
		if err == nil {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			err = (&driver.Cloud{API: d.API, Kube: kube, Log: log, Range: *lbRange, Every: 10 * time.Second}).Run(ctx)
		}
		if err != nil {
			log.Error("cloud controller", "err", err)
			os.Exit(1)
		}
		return
	}
	if *node {
		d.NodeID = *nodeID
		if d.NodeID == "" {
			raw, err := os.ReadFile("/sys/class/dmi/id/product_uuid")
			if err != nil {
				log.Error("node ID", "err", err)
				os.Exit(1)
			}
			d.NodeID = strings.ToLower(strings.TrimSpace(string(raw)))
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := d.Serve(ctx, *endpoint); err != nil {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}
