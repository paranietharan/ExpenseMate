package crypto

import "testing"

func TestCipherEncryptDecrypt(t *testing.T) {
	c, err := NewCipher("my-super-secret-key")
	if err != nil {
		t.Fatalf("NewCipher failed: %v", err)
	}

	plaintext := "JBSWY3DPEHPK3PXP"
	enc1, err := c.Encrypt(plaintext)
	if err != nil {
		t.Fatalf("Encrypt failed: %v", err)
	}
	enc2, err := c.Encrypt(plaintext)
	if err != nil {
		t.Fatalf("Encrypt failed: %v", err)
	}

	if enc1 == plaintext || enc1 == enc2 {
		t.Errorf("expected randomized ciphertext different from plaintext and across calls")
	}

	dec, err := c.Decrypt(enc1)
	if err != nil {
		t.Fatalf("Decrypt failed: %v", err)
	}
	if dec != plaintext {
		t.Errorf("expected %q, got %q", plaintext, dec)
	}

	other, _ := NewCipher("wrong-key")
	if _, err := other.Decrypt(enc1); err == nil {
		t.Errorf("expected decryption with wrong key to fail")
	}

	if _, err := c.Decrypt(enc1 + "tamper"); err == nil {
		t.Errorf("expected tampered ciphertext to fail")
	}
}
