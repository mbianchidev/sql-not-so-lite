package update

import (
	"bytes"
	"context"
	"fmt"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/tuf"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

const (
	signingIssuer   = "https://token.actions.githubusercontent.com"
	signingWorkflow = "https://github.com/" + repository + "/.github/workflows/release.yml@refs/tags/v"
)

// Verifier authenticates a release's checksums file against its signature bundle.
type Verifier func(ctx context.Context, version string, checksums, signature []byte) error

// SigstoreVerifier accepts only files signed by this repository's release
// workflow while it ran for the tag being installed. The trust root ships in
// the binary and is refreshed through TUF, cached in cacheDir.
func SigstoreVerifier(cacheDir string) Verifier {
	return func(ctx context.Context, version string, checksums, signature []byte) error {
		type result struct {
			trusted *root.TrustedRoot
			err     error
		}
		fetched := make(chan result, 1)
		go func() {
			trusted, err := root.FetchTrustedRootWithOptions(tuf.DefaultOptions().WithCachePath(cacheDir).WithContext(ctx))
			fetched <- result{trusted, err}
		}()
		select {
		case <-ctx.Done():
			return fmt.Errorf("refresh signing trust root: %w", ctx.Err())
		case r := <-fetched:
			if r.err != nil {
				return fmt.Errorf("refresh signing trust root: %w", r.err)
			}
			return verifySignature(r.trusted, signingWorkflow+version, checksums, signature)
		}
	}
}

func verifySignature(trusted root.TrustedMaterial, identity string, artifact, signature []byte) error {
	var signed bundle.Bundle
	if err := signed.UnmarshalJSON(signature); err != nil {
		return rejected(fmt.Errorf("read release signature: %w", err))
	}
	return verifyEntity(trusted, identity, artifact, &signed, verify.WithSignedCertificateTimestamps(1))
}

func verifyEntity(trusted root.TrustedMaterial, identity string, artifact []byte, entity verify.SignedEntity, extra ...verify.VerifierOption) error {
	verifier, err := verify.NewVerifier(trusted, append(extra, verify.WithTransparencyLog(1), verify.WithObserverTimestamps(1))...)
	if err != nil {
		return fmt.Errorf("prepare signature verification: %w", err)
	}
	signer, err := verify.NewShortCertificateIdentity(signingIssuer, "", identity, "")
	if err != nil {
		return fmt.Errorf("prepare signer identity: %w", err)
	}
	policy := verify.NewPolicy(verify.WithArtifact(bytes.NewReader(artifact)), verify.WithCertificateIdentity(signer))
	if _, err := verifier.Verify(entity, policy); err != nil {
		return rejected(fmt.Errorf("the release signature is not valid: %w", err))
	}
	return nil
}
