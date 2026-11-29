package main

import (
	"context"
	"log"
	"runtime"
	"sync"

	"github.com/bouwerp/aiman/internal/awscli"
	"github.com/bouwerp/aiman/internal/infra/config"
)

// wireAWSCLI installs or finds the AWS CLI in the background when any
// delegation names an account, and returns a reader for the last Info. It
// never blocks serve start; the state is logged when it changes.
func wireAWSCLI(ctx context.Context, delegations []config.ServeAWSDelegation, home string) func() awscli.Info {
	var mu sync.Mutex
	info := awscli.Info{State: awscli.StateMissing}
	get := func() awscli.Info {
		mu.Lock()
		defer mu.Unlock()
		return info
	}
	wanted := false
	for _, d := range delegations {
		if d.AccountID != "" {
			wanted = true
		}
	}
	arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	if !wanted || runtime.GOOS != "linux" || arch == "" {
		return get
	}
	set := func(i awscli.Info) {
		mu.Lock()
		changed := info.State != i.State || info.Version != i.Version
		info = i
		mu.Unlock()
		if changed {
			log.Printf("aws cli: %s %s %s", i.State, i.Version, i.Path)
		}
	}
	set(awscli.Info{State: awscli.StateInstalling})
	in := &awscli.Installer{Home: home, Arch: arch}
	go func() {
		i, err := in.Ensure(ctx)
		if err != nil {
			log.Printf("aws cli: %v", err)
		}
		set(i)
	}()
	return get
}
