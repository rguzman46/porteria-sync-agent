package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// La URL que el instalador le dice al técnico que ponga en la cámara lleva la
// IP de este PC. Hasta la v1.7.9 era la primera IPv4 de la lista, y en un PC
// con VirtualBox salía 192.168.56.1: la cámara nunca habría llegado. Ahora es
// la de la interfaz por la que Windows alcanza la cámara.
func TestLaIpParaLaCamaraEsLaQueLaAlcanza(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("scripts", "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	ins := string(data)
	if !strings.Contains(ins, "Find-NetRoute -RemoteIPAddress $camara") ||
		!strings.Contains(ins, "Get-IpQueVeLaCamara $CameraHost") {
		t.Fatal("install.ps1 debía elegir la IP con Find-NetRoute hacia la cámara")
	}
	if strings.Contains(ins, "Get-NetIPAddress -AddressFamily IPv4 -ErrorAction SilentlyContinue | Where-Object") {
		t.Fatal("volvió la primera IPv4 de la lista, que en un PC con VirtualBox es la equivocada")
	}
}
