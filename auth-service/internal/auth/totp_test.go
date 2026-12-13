package auth

import (
	"testing"
	"time"
)

func TestTOTPSecretGeneration(t *testing.T) {
	secret, err := GenerateTOTPSecret()
	if err != nil {
		t.Fatalf("Failed to generate TOTP secret: %v", err)
	}
	if len(secret) == 0 {
		t.Error("Generated secret is empty")
	}
}

func TestTOTPCurrentStepValidation(t *testing.T) {
	secret, err := GenerateTOTPSecret()
	if err != nil {
		t.Fatalf("Failed to generate TOTP secret: %v", err)
	}

	currentStep := time.Now().Unix() / 30
	code, err := GenerateTOTPCode(secret, currentStep)
	if err != nil {
		t.Fatalf("Failed to generate code for current step: %v", err)
	}

	step, ok := ValidateTOTPCodeWithStep(secret, code)
	if !ok || step != currentStep {
		t.Errorf("ValidateTOTPCodeWithStep failed for current step: ok=%v step=%d want=%d", ok, step, currentStep)
	}

	codePrev, err := GenerateTOTPCode(secret, currentStep-1)
	if err != nil {
		t.Fatalf("Failed to generate code for previous step: %v", err)
	}
	if stepPrev, ok := ValidateTOTPCodeWithStep(secret, codePrev); !ok || stepPrev != currentStep-1 {
		t.Error("ValidateTOTPCodeWithStep failed for previous step")
	}

	codeNext, err := GenerateTOTPCode(secret, currentStep+1)
	if err != nil {
		t.Fatalf("Failed to generate code for next step: %v", err)
	}
	if stepNext, ok := ValidateTOTPCodeWithStep(secret, codeNext); !ok || stepNext != currentStep+1 {
		t.Error("ValidateTOTPCodeWithStep failed for next step")
	}

	if code != "999999" && codePrev != "999999" && codeNext != "999999" {
		if ValidateTOTPCode(secret, "999999") {
			t.Error("ValidateTOTPCode validated an incorrect code")
		}
	}
}
