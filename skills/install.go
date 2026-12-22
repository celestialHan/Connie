package skills

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"

	"connie/internal/infra/privatefs"
)

// Install syncs the bundled collaboration guide to the instance and Router homes.
// A modified copy is preserved unless the caller explicitly requests force.
func Install(home string, force bool) error {
	if err := installAt(home, force); err != nil {
		return err
	}
	return installAt(filepath.Join(home, "router-home"), force)
}

func installAt(home string, force bool) error {
	if err := privatefs.EnsureDirectory(home); err != nil {
		return err
	}
	for _, dir := range []string{"skills", "skills/collab"} {
		if err := privatefs.EnsureDirectory(filepath.Join(home, dir)); err != nil {
			return err
		}
	}
	path := filepath.Join(home, "skills", "collab", "SKILL.md")
	existing, err := privatefs.Open(path, os.O_RDONLY, false)
	if err == nil {
		raw, readErr := io.ReadAll(io.LimitReader(existing, max(int64(len(Collab)), 64<<10)+1))
		existing.Close()
		if readErr != nil {
			return readErr
		}
		if bytes.Equal(raw, Collab) {
			return nil
		}
		// Upgrade exact copies of earlier bundled skills, including longer versions.
		const routerUpdateSkill = "9f386cb40ec8eb97258d03fcc76c5c1eed26cf4c4ec2fc0cbc728fcd8bd97be5"
		const workerReplySkill = "5149faf1228aa2b4042a275a3682b7162db581ab747acb0583d283a7683b26d4"
		const workerNoticeSkill = "54bc0c49b340e5d6f21c24979c8b6bde0efa86ae599193df69415040612be377"
		const previousSkill = "6770edbbe4a914f6eb8f061a00f9c6e74131ec35820eb18fc7349ed476a18272"
		const approvalSkill = "43cfbac0d7471b3a67d2bd21bfd40614a3618db9ae133b5d5cd1c67e26b24c55"
		const layeredSkill = "13e1a47ade39868541d0f017ff9e43e39f1813e015cc62b929ccb3eab2b22675"
		const compactSkill = "8b6cded2bfcd1bd0301e95f83b5eee01e4c194201821961eba670dc825a18f86"
		const nativeToolSkill = "0867e77e9db40c8f0c80fe090de985977a981ae18b256de9c4f83d5fa0065750"
		const batchJSONSkill = "efcf54974eecd2e4162dbb4478f4e52d3d92463cbdf9e975df5fd16a4910be73"
		const singleItemSkill = "96c2490e6a55f3b13f290527685a8ba554c157ec3d09c47d6b00b4a8f8d08a99"
		const manualAckSkill = "0e4f9681f3947318e6809a64b040ba4b3621b16816974384837bbd125ec1ae38"
		if !force {
			sum := sha256.Sum256(raw)
			switch hex.EncodeToString(sum[:]) {
			case routerUpdateSkill, workerReplySkill, workerNoticeSkill, previousSkill, approvalSkill, layeredSkill, compactSkill, manualAckSkill, singleItemSkill, batchJSONSkill, nativeToolSkill:
			default:
				return errors.New("user-modified collaboration skill")
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return privatefs.Write(path, Collab)
}
