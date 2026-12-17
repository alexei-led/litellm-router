package contract

import "encoding/json"

// Catalog covers the OpenAPI core. Row 1.2 owns additional §8 keys,
// defaults, eligibility, and consistency across entries.
type Catalog struct {
	AliasDefaults           map[string]CatalogName                 `json:"aliasDefaults"`
	Models                  map[CatalogName]CatalogModel           `json:"models"`
	CandidateOrder          []CatalogName                          `json:"candidateOrder"`
	Routes                  CatalogRouteTable                      `json:"routes"`
	Activities              map[Activity]CatalogActivityRouteTable `json:"activities,omitzero" wire:"column-keys"`
	BaselineTier            Tier                                   `json:"baselineTier"`
	Mode                    *Mode                                  `json:"mode,omitzero"`
	ActivityRouting         *ActivityRouting                       `json:"activityRouting,omitzero"`
	Margin                  map[Mode]Probability                   `json:"margin,omitzero"`
	ActivityHorizonRequests map[Activity]uint64                    `json:"activityHorizonRequests,omitzero" wire:"positive-column-values"`
	RoutingEngine           *RoutingEngine                         `json:"routingEngine,omitzero"`
	Rollout                 *Rollout                               `json:"rollout,omitzero"`
	State                   json.RawMessage                        `json:"state" wire:"object"`
	Turn                    json.RawMessage                        `json:"turn" wire:"object"`
	Policy                  json.RawMessage                        `json:"policy" wire:"object"`
	Extra                   map[string]json.RawMessage             `json:"-"`
}

type CatalogName string

type Billing string

const (
	BillingCredits Billing = "credits"
	BillingPlan    Billing = "plan"
)

func (v Billing) IsValid() bool { return enum(v, BillingCredits, BillingPlan) }

type CatalogModel struct {
	ID           CatalogName                `json:"id"`
	GatewayModel CatalogName                `json:"gateway_model"`
	Provider     CatalogName                `json:"provider"`
	Domain       *CatalogName               `json:"domain,omitzero"`
	Account      *CatalogName               `json:"account,omitzero"`
	Billing      Billing                    `json:"billing,omitzero"`
	Efforts      map[Effort]json.RawMessage `json:"efforts" wire:"object-values"`
	Extra        map[string]json.RawMessage `json:"-"`
}

type CatalogRouteTable map[Tier]CatalogRoute
type CatalogActivityRouteTable map[Tier]CatalogActivityRoute

type CatalogRoute struct {
	Model  CatalogName `json:"model"`
	Effort Effort      `json:"effort"`
}

type CatalogActivityRoute struct {
	Model  *CatalogName `json:"model,omitzero"`
	Effort *Effort      `json:"effort,omitzero"`
}

type Rollout struct {
	State  RolloutState  `json:"state"`
	Engine RolloutEngine `json:"engine"`
}

type catalogJSON Catalog
type catalogModelJSON CatalogModel

func (v *Catalog) UnmarshalJSON(data []byte) error {
	return unmarshalOpen(data, (*catalogJSON)(v), &v.Extra)
}
func (v Catalog) MarshalJSON() ([]byte, error) { return marshalOpen(catalogJSON(v), v.Extra) }
func (v *CatalogModel) UnmarshalJSON(data []byte) error {
	return unmarshalOpen(data, (*catalogModelJSON)(v), &v.Extra)
}
func (v CatalogModel) MarshalJSON() ([]byte, error) { return marshalOpen(catalogModelJSON(v), v.Extra) }
