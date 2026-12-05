/*
Copyright 2025.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/a8m/envsubst"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/unmango/thecluster-operator/internal/controller/pia"
	"github.com/unmango/thecluster-operator/test/utils"
)

var (
	skipCertManagerInstall        = os.Getenv("CERT_MANAGER_INSTALL_SKIP") == "true"
	isCertManagerAlreadyInstalled = false
	projectImage                  = "ghcr.io/unmango/thecluster-operator:v0.0.1"

	// The Repository controller watches AutoscalingRunnerSets, and a watch on a
	// kind the API server does not serve never syncs: the manager exits when the
	// cache sync times out and restarts every couple of minutes. Kind has no
	// actions-runner-controller, so the suite installs the stand-in CRD the
	// envtest suite uses.
	arcCRD = "internal/controller/actions/testdata/actions.github.com_autoscalingrunnersets.yaml"

	piafakeImage    = "piafake:e2e"
	piafakeManifest = "test/e2e/piafake/piafake.yaml"
)

func TestE2E(t *testing.T) {
	RegisterFailHandler(Fail)
	_, _ = fmt.Fprintf(GinkgoWriter, "Starting thecluster-operator integration test suite\n")
	RunSpecs(t, "e2e suite")
}

var _ = BeforeSuite(func() {
	By("building the manager(Operator) image")
	cmd := exec.Command("make", "docker-build", fmt.Sprintf("IMG=%s", projectImage))
	_, err := utils.Run(cmd)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to build the manager(Operator) image")

	By("loading the manager(Operator) image on Kind")
	err = utils.LoadImageToKindClusterWithName(projectImage)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to load the manager(Operator) image into Kind")

	By("installing the AutoscalingRunnerSet CRD")
	cmd = exec.Command("kubectl", "apply", "-f", arcCRD)
	_, err = utils.Run(cmd)
	ExpectWithOffset(1, err).NotTo(HaveOccurred(), "Failed to install the AutoscalingRunnerSet CRD")

	deployPIAFake()

	if !skipCertManagerInstall {
		By("checking if cert manager is installed already")
		isCertManagerAlreadyInstalled = utils.IsCertManagerCRDsInstalled()
		if !isCertManagerAlreadyInstalled {
			_, _ = fmt.Fprintf(GinkgoWriter, "Installing CertManager...\n")
			Expect(utils.InstallCertManager()).To(Succeed(), "Failed to install CertManager")
		} else {
			_, _ = fmt.Fprintf(GinkgoWriter, "WARNING: CertManager is already installed. Skipping installation...\n")
		}
	}
})

// deployPIAFake points PIA's hostnames at test/e2e/piafake, since the real
// API rate-limits the logins CI makes.
func deployPIAFake() {
	GinkgoHelper()
	// The fake checks these against what the WireguardConfig sample passes.
	Expect(os.Setenv("PIA_USER", "p0000000")).To(Succeed())
	Expect(os.Setenv("PIA_PASS", "piafake-password")).To(Succeed())

	By("building and loading the fake PIA API image")
	_, err := utils.Run(exec.Command("docker", "build", "-t", piafakeImage,
		"--build-arg", "GENERATOR="+pia.DefaultGeneratorImage, "test/e2e/piafake"))
	Expect(err).NotTo(HaveOccurred())
	Expect(utils.LoadImageToKindClusterWithName(piafakeImage)).To(Succeed())

	By("deploying the fake PIA API")
	manifest, err := envsubst.ReadFile(piafakeManifest)
	Expect(err).NotTo(HaveOccurred())
	cmd := exec.Command("kubectl", "apply", "-f", "-")
	cmd.Stdin = bytes.NewReader(manifest)
	_, err = utils.Run(cmd)
	Expect(err).NotTo(HaveOccurred())

	By("resolving PIA's hostnames to the fake")
	ip, err := utils.Run(exec.Command("kubectl", "get", "service", "piafake", "-o", "jsonpath={.spec.clusterIP}"))
	Expect(err).NotTo(HaveOccurred())
	corefile, err := utils.Run(exec.Command("kubectl", "get", "configmap", "coredns",
		"-n", "kube-system", "-o", "jsonpath={.data.Corefile}"))
	Expect(err).NotTo(HaveOccurred())
	hosts := fmt.Sprintf(".:53 {\n    hosts {\n        %s www.privateinternetaccess.com serverlist.piaservers.net\n"+
		"        fallthrough\n    }", ip)
	patch, err := json.Marshal(map[string]any{"data": map[string]string{
		"Corefile": strings.Replace(corefile, ".:53 {", hosts, 1),
	}})
	Expect(err).NotTo(HaveOccurred())
	steps := [][]string{
		{"patch", "configmap", "coredns", "-n", "kube-system", "--type", "merge", "-p", string(patch)},
		{"rollout", "restart", "deployment", "coredns", "-n", "kube-system"},
		{"rollout", "status", "deployment", "coredns", "-n", "kube-system", "--timeout", "2m"},
	}
	// A rerun on the same kind cluster finds the hosts block already there.
	if strings.Contains(corefile, "serverlist.piaservers.net") {
		steps = nil
	}
	// A rerun rebuilds the image under the same tag.
	steps = append(steps,
		[]string{"rollout", "restart", "deployment", "piafake"},
		[]string{"rollout", "status", "deployment", "piafake", "--timeout", "2m"})
	for _, args := range steps {
		_, err = utils.Run(exec.Command("kubectl", args...))
		Expect(err).NotTo(HaveOccurred())
	}
}

var _ = AfterSuite(func() {
	By("removing the AutoscalingRunnerSet CRD")
	cmd := exec.Command("kubectl", "delete", "--ignore-not-found", "-f", arcCRD)
	if _, err := utils.Run(cmd); err != nil {
		_, _ = fmt.Fprintf(GinkgoWriter, "warning: %v\n", err)
	}

	// Teardown CertManager after the suite if not skipped and if it was not already installed
	if !skipCertManagerInstall && !isCertManagerAlreadyInstalled {
		_, _ = fmt.Fprintf(GinkgoWriter, "Uninstalling CertManager...\n")
		utils.UninstallCertManager()
	}
})
