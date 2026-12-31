package caps

import (
	"encoding/json"
	"strings"
	"testing"
)

func validateGui(t *testing.T, payload string) error {
	t.Helper()
	guiGateAn(t)
	c := GuiScreenshot()
	return c.Validate(json.RawMessage(payload))
}

func TestGuiScreenshotValidateDefaults(t *testing.T) {
	// Leerer Payload: monitor 0 (Default), format leer -> Validate
	// akzeptiert beides; der Handler normalisiert.
	if err := validateGui(t, `{}`); err != nil {
		t.Fatalf("{} muss gelten: %v", err)
	}
}

func TestGuiScreenshotValidateMonitorZwei(t *testing.T) {
	err := validateGui(t, `{"monitor":2}`)
	if err == nil || !strings.Contains(err.Error(), "Phase 2") {
		t.Fatalf("monitor 2 muss laut 'Phase 2' ablehnen, bekam: %v", err)
	}
}

func TestGuiScreenshotValidateMonitorNegativ(t *testing.T) {
	err := validateGui(t, `{"monitor":-1}`)
	if err == nil {
		t.Fatal("monitor -1 muss laut ablehnen")
	}
}

func TestGuiScreenshotValidateFormat(t *testing.T) {
	if err := validateGui(t, `{"format":"jpeg"}`); err != nil {
		t.Fatalf("jpeg muss gelten: %v", err)
	}
	err := validateGui(t, `{"format":"tiff"}`)
	if err == nil || !strings.Contains(err.Error(), "png oder jpeg") {
		t.Fatalf("tiff muss laut ablehnen, bekam: %v", err)
	}
}

func TestGuiScreenshotValidateRegion(t *testing.T) {
	if err := validateGui(t, `{"region":{"x":10,"y":20,"width":30,"height":40}}`); err != nil {
		t.Fatalf("gueltige region muss gelten: %v", err)
	}
	err := validateGui(t, `{"region":{"x":-1,"y":0,"width":10,"height":10}}`)
	if err == nil {
		t.Fatal("region mit x=-1 muss laut ablehnen")
	}
	err = validateGui(t, `{"region":{"x":0,"y":0,"width":0,"height":10}}`)
	if err == nil {
		t.Fatal("region mit width=0 muss laut ablehnen")
	}
}

func TestGuiScreenshotValidateUnbekanntesFeld(t *testing.T) {
	err := validateGui(t, `{"monitor":0,"tilt":5}`)
	if err == nil {
		t.Fatal("unbekanntes Feld muss laut ablehnen (strikt)")
	}
}