package provider

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const (
	// envAccInvitations opts into live invitation acceptance tests. Optimi Platform
	// fails closed with 503 invitations_unavailable unless runtime settings
	// (notifications/email, platform/urls) and the invitations/token-key secret
	// are configured on the target stack.
	envAccInvitations = "OPTIMI_ACC_INVITATIONS"

	// invitationEditCooldownBuffer exceeds Platform's 60s invitations.ResendCooldown
	// so live PATCH /v1/invitations/{invitationId} steps do not hit 429 resend_cooldown.
	invitationEditCooldownBuffer = 62 * time.Second
)

func testAccUniqueSuffix(t *testing.T) string {
	t.Helper()
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err != nil {
		t.Fatalf("generate acceptance test suffix: %v", err)
	}
	return hex.EncodeToString(buf[:])
}

func testAccCheckAttrPositiveInt(resourceName, attr string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[resourceName]
		if !ok {
			return fmt.Errorf("resource %s not found in state", resourceName)
		}
		raw, ok := rs.Primary.Attributes[attr]
		if !ok {
			return fmt.Errorf("attribute %s.%s not found in state", resourceName, attr)
		}
		n, err := strconv.Atoi(raw)
		if err != nil {
			return fmt.Errorf("attribute %s.%s = %q is not an integer: %w", resourceName, attr, raw, err)
		}
		if n <= 0 {
			return fmt.Errorf("attribute %s.%s = %d, want > 0", resourceName, attr, n)
		}
		return nil
	}
}

func testAccCheckListContainsField(resourceName, listAttr, field, want string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[resourceName]
		if !ok {
			return fmt.Errorf("resource %s not found in state", resourceName)
		}
		countRaw, ok := rs.Primary.Attributes[listAttr+".#"]
		if !ok {
			return fmt.Errorf("attribute %s.%s.# not found in state", resourceName, listAttr)
		}
		count, err := strconv.Atoi(countRaw)
		if err != nil {
			return fmt.Errorf("attribute %s.%s.# = %q is not an integer: %w", resourceName, listAttr, countRaw, err)
		}
		for i := range count {
			key := fmt.Sprintf("%s.%d.%s", listAttr, i, field)
			if rs.Primary.Attributes[key] == want {
				return nil
			}
		}
		return fmt.Errorf("%s.%s did not contain an element with %s=%q (checked %d items)", resourceName, listAttr, field, want, count)
	}
}

func TestAccCatalogDataSources(t *testing.T) {
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: `
provider "optimi" {}

data "optimi_current_user" "me" {}
data "optimi_scopes" "all" {}
data "optimi_features" "all" {}
data "optimi_roles" "all" {}
data "optimi_tenants" "active" {}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("data.optimi_current_user.me", "subject"),
					testAccCheckAttrPositiveInt("data.optimi_current_user.me", "roles.#"),
					testAccCheckAttrPositiveInt("data.optimi_current_user.me", "scopes.#"),
					testAccCheckAttrPositiveInt("data.optimi_scopes.all", "scopes.#"),
					testAccCheckListContainsField("data.optimi_scopes.all", "scopes", "name", "analytics:logs:read"),
					testAccCheckListContainsField("data.optimi_scopes.all", "scopes", "name", "platform:admin:access"),
					testAccCheckAttrPositiveInt("data.optimi_features.all", "features.#"),
					testAccCheckAttrPositiveInt("data.optimi_roles.all", "roles.#"),
					testAccCheckListContainsField("data.optimi_roles.all", "roles", "name", "platform-admin"),
					testAccCheckListContainsField("data.optimi_roles.all", "roles", "name", "customer-admin"),
					testAccCheckListContainsField("data.optimi_roles.all", "roles", "name", "customer-viewer"),
					testAccCheckAttrPositiveInt("data.optimi_tenants.active", "tenants.#"),
				),
			},
		},
	})
}

func TestAccRoleLifecycle(t *testing.T) {
	suffix := testAccUniqueSuffix(t)
	customerRoleName := "tf-acc-cust-" + suffix
	staffRoleName := "tf-acc-staff-" + suffix

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
provider "optimi" {}

resource "optimi_role" "customer" {
  name         = %q
  kind         = "customer"
  label        = "TF Acc Customer Role"
  description  = "Created by terraform-provider-optimi acceptance test"
  audit_reason = "Create acceptance test customer role"
  scopes = [
    "analytics:logs:read",
    "analytics:performance:read",
  ]
}

resource "optimi_role" "staff" {
  name         = %q
  kind         = "staff"
  label        = "TF Acc Staff Role"
  description  = "Created by terraform-provider-optimi acceptance test"
  audit_reason = "Create acceptance test staff role"
  scopes = [
    "platform:tenancy:read-all",
    "tasks:jobs:read",
  ]
}
`, customerRoleName, staffRoleName),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_role.customer", "name", customerRoleName),
					resource.TestCheckResourceAttr("optimi_role.customer", "kind", "customer"),
					resource.TestCheckResourceAttr("optimi_role.customer", "label", "TF Acc Customer Role"),
					resource.TestCheckResourceAttr("optimi_role.customer", "description", "Created by terraform-provider-optimi acceptance test"),
					resource.TestCheckResourceAttr("optimi_role.customer", "builtin", "false"),
					resource.TestCheckResourceAttr("optimi_role.customer", "version", "1"),
					resource.TestCheckResourceAttr("optimi_role.customer", "scopes.#", "2"),
					resource.TestCheckTypeSetElemAttr("optimi_role.customer", "scopes.*", "analytics:logs:read"),
					resource.TestCheckTypeSetElemAttr("optimi_role.customer", "scopes.*", "analytics:performance:read"),
					resource.TestCheckResourceAttr("optimi_role.staff", "name", staffRoleName),
					resource.TestCheckResourceAttr("optimi_role.staff", "kind", "staff"),
					resource.TestCheckResourceAttr("optimi_role.staff", "label", "TF Acc Staff Role"),
					resource.TestCheckResourceAttr("optimi_role.staff", "builtin", "false"),
					resource.TestCheckResourceAttr("optimi_role.staff", "version", "1"),
					resource.TestCheckResourceAttr("optimi_role.staff", "scopes.#", "2"),
					resource.TestCheckTypeSetElemAttr("optimi_role.staff", "scopes.*", "platform:tenancy:read-all"),
					resource.TestCheckTypeSetElemAttr("optimi_role.staff", "scopes.*", "tasks:jobs:read"),
				),
			},
			{
				Config: fmt.Sprintf(`
provider "optimi" {}

resource "optimi_role" "customer" {
  name         = %q
  kind         = "customer"
  label        = "TF Acc Customer Role Updated"
  description  = "Updated by terraform-provider-optimi acceptance test"
  audit_reason = "Update acceptance test customer role"
  scopes = [
    "analytics:logs:read",
    "analytics:performance:read",
    "analytics:export:read",
  ]
}

resource "optimi_role" "staff" {
  name         = %q
  kind         = "staff"
  label        = "TF Acc Staff Role Updated"
  description  = ""
  audit_reason = "Update acceptance test staff role"
  scopes = [
    "platform:tenancy:read-all",
    "tasks:jobs:read",
    "alerts:rules:read",
  ]
}
`, customerRoleName, staffRoleName),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_role.customer", "label", "TF Acc Customer Role Updated"),
					resource.TestCheckResourceAttr("optimi_role.customer", "description", "Updated by terraform-provider-optimi acceptance test"),
					resource.TestCheckResourceAttr("optimi_role.customer", "version", "2"),
					resource.TestCheckResourceAttr("optimi_role.customer", "scopes.#", "3"),
					resource.TestCheckTypeSetElemAttr("optimi_role.customer", "scopes.*", "analytics:export:read"),
					resource.TestCheckResourceAttr("optimi_role.staff", "label", "TF Acc Staff Role Updated"),
					resource.TestCheckResourceAttr("optimi_role.staff", "description", ""),
					resource.TestCheckResourceAttr("optimi_role.staff", "version", "2"),
					resource.TestCheckResourceAttr("optimi_role.staff", "scopes.#", "3"),
					resource.TestCheckTypeSetElemAttr("optimi_role.staff", "scopes.*", "alerts:rules:read"),
				),
			},
			{
				ResourceName:                         "optimi_role.customer",
				ImportState:                          true,
				ImportStateId:                        customerRoleName,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "name",
				ImportStateVerifyIgnore:              []string{"audit_reason"},
			},
			{
				ResourceName:                         "optimi_role.staff",
				ImportState:                          true,
				ImportStateId:                        staffRoleName,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "name",
				ImportStateVerifyIgnore:              []string{"audit_reason"},
			},
		},
	})
}

func TestAccTenantAndEntitlementLifecycle(t *testing.T) {
	suffix := testAccUniqueSuffix(t)
	tenantSlug := "tf-acc-" + suffix
	initialDisplayName := "TF Acc Tenant " + suffix
	updatedDisplayName := "TF Acc Tenant Updated " + suffix

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
provider "optimi" {}

resource "optimi_tenant" "test" {
  slug                   = %q
  display_name           = %q
  kind                   = "customer"
  plan                   = "business"
  active                 = true
  archive_retention_days = 14
  deactivate_on_destroy  = true
}

data "optimi_tenant" "by_slug" {
  slug = optimi_tenant.test.slug
}

resource "optimi_tenant_entitlement" "exports" {
  tenant_id = optimi_tenant.test.id
  name      = "exports"
  enabled   = true
  limits_json = jsonencode({
    exports_per_month = 250
    rows_per_export   = 2000000
    bytes_per_export  = 2147483648
    retention_days    = 7
  })
}
`, tenantSlug, initialDisplayName),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("optimi_tenant.test", "id"),
					resource.TestCheckResourceAttr("optimi_tenant.test", "slug", tenantSlug),
					resource.TestCheckResourceAttr("optimi_tenant.test", "display_name", initialDisplayName),
					resource.TestCheckResourceAttr("optimi_tenant.test", "kind", "customer"),
					resource.TestCheckResourceAttr("optimi_tenant.test", "plan", "business"),
					resource.TestCheckResourceAttr("optimi_tenant.test", "active", "true"),
					resource.TestCheckResourceAttr("optimi_tenant.test", "archive_retention_days", "14"),
					resource.TestCheckResourceAttr("optimi_tenant.test", "deactivate_on_destroy", "true"),
					resource.TestCheckResourceAttrPair("data.optimi_tenant.by_slug", "id", "optimi_tenant.test", "id"),
					resource.TestCheckResourceAttr("data.optimi_tenant.by_slug", "display_name", initialDisplayName),
					resource.TestCheckResourceAttr("data.optimi_tenant.by_slug", "archive_retention_days", "14"),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "name", "exports"),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "enabled", "true"),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "is_override", "true"),
				),
			},
			{
				Config: fmt.Sprintf(`
provider "optimi" {}

resource "optimi_tenant" "test" {
  slug                   = %q
  display_name           = %q
  kind                   = "customer"
  plan                   = "business"
  active                 = true
  archive_retention_days = 21
  deactivate_on_destroy  = true
}

resource "optimi_tenant_entitlement" "exports" {
  tenant_id = optimi_tenant.test.id
  name      = "exports"
  enabled   = true
  limits_json = jsonencode({
    exports_per_month = 300
    rows_per_export   = 2000000
    bytes_per_export  = 2147483648
    retention_days    = 14
  })
}
`, tenantSlug, updatedDisplayName),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant.test", "display_name", updatedDisplayName),
					resource.TestCheckResourceAttr("optimi_tenant.test", "archive_retention_days", "21"),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "enabled", "true"),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "is_override", "true"),
				),
			},
			{
				ResourceName:            "optimi_tenant.test",
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"plan"},
			},
			{
				ResourceName:      "optimi_tenant_entitlement.exports",
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func TestAccInvitationLifecycle(t *testing.T) {
	if os.Getenv(resource.EnvTfAcc) != "" && strings.TrimSpace(os.Getenv(envAccInvitations)) != "1" {
		t.Skipf("set %s=1 on a Platform stack with notifications/email, platform/urls, and invitations/token-key configured to run invitation acceptance tests", envAccInvitations)
	}

	suffix := testAccUniqueSuffix(t)
	tenantSlug := "tf-acc-inv-" + suffix
	displayName := "TF Acc Invitation Tenant " + suffix
	initialEmail := fmt.Sprintf("tf-acc-1-%s@example.invalid", suffix)
	updatedEmail := fmt.Sprintf("tf-acc-2-%s@example.invalid", suffix)

	var issuedAt time.Time

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
provider "optimi" {}

resource "optimi_tenant" "test" {
  slug                  = %q
  display_name          = %q
  kind                  = "customer"
  plan                  = "business"
  deactivate_on_destroy = true
}

resource "optimi_invitation" "member" {
  tenant_id = optimi_tenant.test.id
  email     = %q
  roles     = ["customer-viewer"]
}
`, tenantSlug, displayName, initialEmail),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("optimi_invitation.member", "id"),
					resource.TestCheckResourceAttr("optimi_invitation.member", "email", initialEmail),
					resource.TestCheckResourceAttr("optimi_invitation.member", "status", "pending"),
					resource.TestCheckResourceAttr("optimi_invitation.member", "generation", "1"),
					resource.TestCheckResourceAttr("optimi_invitation.member", "roles.#", "1"),
					resource.TestCheckTypeSetElemAttr("optimi_invitation.member", "roles.*", "customer-viewer"),
					func(s *terraform.State) error {
						issuedAt = time.Now()
						if rs, ok := s.RootModule().Resources["optimi_invitation.member"]; ok {
							if raw := rs.Primary.Attributes["issued_at"]; raw != "" {
								if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
									issuedAt = parsed
								}
							}
						}
						return nil
					},
				),
			},
			{
				PreConfig: func() {
					// Platform enforces a 60s resend cooldown between issuing invitation links
					// (returning 429 resend_cooldown on PATCH /v1/invitations/{id} within the window).
					if issuedAt.IsZero() {
						return
					}
					wait := time.Until(issuedAt.Add(invitationEditCooldownBuffer))
					if wait <= 0 {
						return
					}
					timer := time.NewTimer(wait)
					defer timer.Stop()
					select {
					case <-timer.C:
					case <-t.Context().Done():
					}
				},
				Config: fmt.Sprintf(`
provider "optimi" {}

resource "optimi_tenant" "test" {
  slug                  = %q
  display_name          = %q
  kind                  = "customer"
  plan                  = "business"
  deactivate_on_destroy = true
}

resource "optimi_invitation" "member" {
  tenant_id = optimi_tenant.test.id
  email     = %q
  roles     = ["customer-admin", "customer-viewer"]
}
`, tenantSlug, displayName, updatedEmail),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_invitation.member", "email", updatedEmail),
					resource.TestCheckResourceAttr("optimi_invitation.member", "status", "pending"),
					resource.TestCheckResourceAttr("optimi_invitation.member", "generation", "2"),
					resource.TestCheckResourceAttr("optimi_invitation.member", "roles.#", "2"),
					resource.TestCheckTypeSetElemAttr("optimi_invitation.member", "roles.*", "customer-admin"),
					resource.TestCheckTypeSetElemAttr("optimi_invitation.member", "roles.*", "customer-viewer"),
				),
			},
			{
				ResourceName:      "optimi_invitation.member",
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateIdFunc: func(s *terraform.State) (string, error) {
					rs, ok := s.RootModule().Resources["optimi_invitation.member"]
					if !ok {
						return "", fmt.Errorf("resource optimi_invitation.member not found in state")
					}
					return formatCompositeID(rs.Primary.Attributes["tenant_id"], rs.Primary.ID), nil
				},
			},
			// Explicitly revoke the invitation while keeping the tenant active before final teardown.
			{
				Config: fmt.Sprintf(`
provider "optimi" {}

resource "optimi_tenant" "test" {
  slug                  = %q
  display_name          = %q
  kind                  = "customer"
  plan                  = "business"
  deactivate_on_destroy = true
}
`, tenantSlug, displayName),
				Check: resource.TestCheckResourceAttr("optimi_tenant.test", "active", "true"),
			},
		},
	})
}
