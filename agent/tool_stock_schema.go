package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/aozerbe/latticeops/db"
)

func init() {
	db.IsStockToolDescription = IsPriorStockDescription
	db.IsStockToolSchema = IsPriorStockSchema
}

// legacyStockSchemaHashes lists entire InputSchema SHA-256 digests (over
// encoding/json.Marshal of the schema map — compact, key-sorted) of prior-stock
// factory schemas whose persisted rows would otherwise pin a known structural
// defect forever: wireTools seeds tool rows first-insert-only, and ToolResolve
// overlays the stored schema onto the current factory tool, so fixing the factory
// alone never reaches existing installs.
//
// Recognition is exact: a row whose schema differs from prior stock by even one
// byte (page edits, custom defaults, added properties) never matches and is
// preserved untouched. Substitution happens only at runtime resolution; stored
// rows are never rewritten.
var legacyStockSchemaHashes = map[string][]string{
	"add_intent": {
		// Prior English stock: intents.items advertised as a bare {type:object}
		// with no per-item properties and no required summary.
		"eb9a45a0576028f7fde38c6b49f1a952ac6a37dfef8f2ed15d244759e938032d",
		// Prior Korean stock, same structural omission.
		"5c70e9aee8f4c0e48037dfcaf37d118eeafb1f90ef678070b9134ad70c32ecc8",
		// Prior zh-Hans stock, same structural omission.
		"4f1e846d98a2d864aaba60343c43646724370f4a4373ec126cce39315bbb00c0",
		// Prior zh-Hant, Japanese and Spanish stock from dev 7af06f1,
		// captured from the factory with the same structural omission.
		"862675cbf388df6d6dbd00afa3ebb1d7ccd446da18b605094c5d9b2bc9323c8a",
		"6375a464712bdb225d5b9c114047dcbb62ddfe5b34792b29fa113d27a1cad6ab",
		"77e347d710add637c0e3a5401ff3f5a1f0c987d5baee46918c13d67ab44273b9",
	},
	"add_company_scope":  {"36b84e5f468233cfacca9988c4d6cb220ff9762456ed0ce6624607f390c305de"},
	"add_task_scope":     {"3c932bdb2a5af503c2c39e4a391a92fa4ca270d6a7c17b8d2dd0caf21b32fbca"},
	"create_custom_tool": {"c65deac3d74966a81b826a4933975d30eb0037da3b5d8ed857e6917a5614a86e"},
	"create_mcp":         {"17c4139f45f587003d8bd6d81cdc75ae93a9ec97fcfa8b41cb895504aa5020e7"},
	"get_finding_traffic": {
		"7908a9ddc856d96f691d27379e9d612f9b9216560a1f811a6e19faa5eea3c4db",
	},
	"insert_assets":        {"2270cea0c1c35703b8cf902c0b65ad68ac763caae8be9528d9fa552353530bec"},
	"list_assets":          {"3a0f2dc77175c64e98efa450b536ac7d5fcba43f5a7990eae8f58d50ae4fa982"},
	"list_untested_assets": {"004fda3da984a98871b726979c8eb43eecdc8c4a309a6576662f0e375f512e12"},
	"record_fact":          {"b95b5b56e560a25e80f901bbaecc85da0bab17d9bbfe8b60f88c0b257a9469a7"},
	"report_finding":       {"f8f8d40238e076a5e6ba9f46e7acb5f4ec8c31346a857ffa5c1f392c1d78813d"},
	"set_constraints":      {"69691ecf3628ccfe7b71fad6f18ef3f6d57beab6c31ed92be5bced51c06207c2"},
	"set_goals":            {"f6722541495e30c7b980e3925cac8089f3fc2d2b09f8c1831cf1406a7c9b173e"},
	"update_custom_tool":   {"7d8a3e1b7a41b5bf0db9c75e4ab0d3d4079297aa5774ad9d6e5f21faec7e217a"},
	"update_mcp":           {"2171ddbdfc3e9d7358c6c5ca5778a2f546d974e5d6ab720d4e90903a6b5d4ced"},
}

// priorStockSchemaHashes records SHA-256 digests of all 4f15d20 stock schemas
// (canonical Go json.Marshal encoding) so db.RefreshToolDefaults only refreshes
// untouched stock schemas and preserves operator edits.
var priorStockSchemaHashes = map[string][]string{
	"add_company_scope":            {"36b84e5f468233cfacca9988c4d6cb220ff9762456ed0ce6624607f390c305de"},
	"add_hint":                     {"e25eca8a7b5d8499f06947dafadeb658ef6ead471180de94ad1ccbf401ab1e6a"},
	"add_intent":                   {"b2cd96843af9d473bd13a0a9246aef9a016a4dce1da783b3621649681ece2b44"},
	"add_task_hint":                {"6fb6e79aef2b8f94c55bd9529efae101d91d130895caa0b778a4303acc400897"},
	"add_task_scope":               {"3c932bdb2a5af503c2c39e4a391a92fa4ca270d6a7c17b8d2dd0caf21b32fbca"},
	"bind_finding_traffic":         {"6ae9d583bc52f2eddfd73353fdb75d4de5b9d944334b65c5dceafba726603634"},
	"create_custom_tool":           {"c65deac3d74966a81b826a4933975d30eb0037da3b5d8ed857e6917a5614a86e"},
	"create_mcp":                   {"17c4139f45f587003d8bd6d81cdc75ae93a9ec97fcfa8b41cb895504aa5020e7"},
	"create_skill":                 {"708a91c9b43f8a6b0137e5867132c6ddce7f1c9b49d2499afd3db83040928529"},
	"delete_assets_by_host":        {"e814f45a032006d296f0bb617629d1d9716cb0ef6910d4ef501fdbc6eb09eb5f"},
	"expand_digest":                {"45681d49feb778ea61e1bfe70d14ebecd26f46d86623b32b687a49c8385c1d8a"},
	"get_finding_retest_context":   {"efddc7bd8bbcef73a14eb1ace1ffdaec81e518ef1e13c1e9271d0b8acb694a49"},
	"get_finding_traffic":          {"7908a9ddc856d96f691d27379e9d612f9b9216560a1f811a6e19faa5eea3c4db"},
	"get_task_graph":               {"fe2b58ec597af0ae5917f9a547518f98b7a9e110c9f94cbfe0177e44024ebf65"},
	"get_task_node_detail":         {"04f25c8aae95a00cebdd0602016d87d35d52b627d36635586ecf74a67bdd50e0"},
	"get_task_worker_trace":        {"d6f9319d57d32f7649e33d11a1747d31b90fe0dbc633e8f5fc82c8f22b36caeb"},
	"get_worker_output":            {"38a79f453520764fc20a4c5473e354d4eb627a48dec2f7c856a75144ee377b28"},
	"get_worker_trace":             {"7f3bfef2661e5a6561bbbe0917929682163868c5184899c6380a0ecf390348b0"},
	"goal_met":                     {"18da33daecdc6eeb7fd97e0e8334e2203842e56353d05828f5e75298451d5a7b"},
	"graph_overview":               {"efddc7bd8bbcef73a14eb1ace1ffdaec81e518ef1e13c1e9271d0b8acb694a49"},
	"insert_assets":                {"2270cea0c1c35703b8cf902c0b65ad68ac763caae8be9528d9fa552353530bec"},
	"kill_work":                    {"c6503ba9b4fc62eeea1a9f915a0e4446f019c9c571cced6e5d0b142688827f03"},
	"list_assets":                  {"3a0f2dc77175c64e98efa450b536ac7d5fcba43f5a7990eae8f58d50ae4fa982"},
	"list_companies":               {"7d3b2ad617d9ac466d6b869c4545836d88c0be9d3002e9a83a62b208717f7363"},
	"list_facts":                   {"5154f75a93e8776b675ed219775587024c64f92300af8ddf2a50018b6391b33f"},
	"list_findings":                {"efddc7bd8bbcef73a14eb1ace1ffdaec81e518ef1e13c1e9271d0b8acb694a49"},
	"list_goals":                   {"efddc7bd8bbcef73a14eb1ace1ffdaec81e518ef1e13c1e9271d0b8acb694a49"},
	"list_llm_profiles":            {"efddc7bd8bbcef73a14eb1ace1ffdaec81e518ef1e13c1e9271d0b8acb694a49"},
	"list_task_findings":           {"fe2b58ec597af0ae5917f9a547518f98b7a9e110c9f94cbfe0177e44024ebf65"},
	"list_task_worker_traces":      {"fe2b58ec597af0ae5917f9a547518f98b7a9e110c9f94cbfe0177e44024ebf65"},
	"list_tasks":                   {"efddc7bd8bbcef73a14eb1ace1ffdaec81e518ef1e13c1e9271d0b8acb694a49"},
	"list_untested_assets":         {"004fda3da984a98871b726979c8eb43eecdc8c4a309a6576662f0e375f512e12"},
	"node_detail":                  {"5761f17b78a8cdf4b6ef693c7bc603108301f29c408822bf6e429c72e4adda2c"},
	"pause_task":                   {"84cb6919d255b09fb82d064e8b58fd5d4a821c252fd98ff94d3d5aac13335905"},
	"prove_goal":                   {"d25c9b23fd09f5dccdb1abd29699353239ce90fa645d3fe687eca9a0f3cb5d78"},
	"record_fact":                  {"b95b5b56e560a25e80f901bbaecc85da0bab17d9bbfe8b60f88c0b257a9469a7"},
	"record_finding_retest_result": {"a4a3425375b5b8fd438444246fd3c1d7deacd2ebf2f67cd3899f53723061f6be"},
	"report_finding":               {"f8f8d40238e076a5e6ba9f46e7acb5f4ec8c31346a857ffa5c1f392c1d78813d"},
	"search_all_worker_traces":     {"dad2c63d7495ecf3c6fd02ec7750befeb59aacd4c51885809935390e526cd061"},
	"search_host_tools":            {"ef45747a5235603e54e9d27899a32dce2e8696a0ff6e204b73a97a0a24512d0d"},
	"search_task_worker_traces":    {"c8e0314a7b6861917cba8262b605c2142e1b6b935fe7c874b45171e1798abf4c"},
	"set_constraints":              {"69691ecf3628ccfe7b71fad6f18ef3f6d57beab6c31ed92be5bced51c06207c2"},
	"set_goals":                    {"f6722541495e30c7b980e3925cac8089f3fc2d2b09f8c1831cf1406a7c9b173e"},
	"spawn_task":                   {"fb74e788a1676735502c6106a281f22e8835426920323c9a6b9966ff833c3dd8"},
	"steer_work":                   {"4c0883d7ac5131f6c6f4f8500b9e22f1bc98845384e1474cd64329a80b180fb6"},
	"traffic_blob":                 {"2252933d9bcc4ab76c4c3808ef1e6d5fbe1f51b90daeef3fb411bf36649859bb"},
	"traffic_get":                  {"434b84ca2fe3fd9bab216debd5749e814df4ed2ff0f257cbe09ee0bdd07b8b13"},
	"traffic_search":               {"388a1d3d520f204a53c9f3a1ffeeffa125f528822a0b08fc6abab5f7b6c8092b"},
	"update_custom_tool":           {"7d8a3e1b7a41b5bf0db9c75e4ab0d3d4079297aa5774ad9d6e5f21faec7e217a"},
	"update_finding_report":        {"4e67b273a1814a615480b20a1c13a2d5563f907e5b29eefff2370dd5bb49837b"},
	"update_mcp":                   {"2171ddbdfc3e9d7358c6c5ca5778a2f546d974e5d6ab720d4e90903a6b5d4ced"},
	"update_skill_file":            {"db5e36c531d137ac7e2e7f206e0a1f17e1cae1eacee9ef09a79bb3cce535a86d"},
}

// IsPriorStockSchema reports whether canonical (compact, key-sorted JSON) matches
// any registered prior-stock schema for key.
func IsPriorStockSchema(key string, canonical []byte) bool {
	if len(canonical) == 0 {
		return false
	}
	sum := sha256.Sum256(canonical)
	digest := hex.EncodeToString(sum[:])
	for _, want := range priorStockSchemaHashes[key] {
		if digest == want {
			return true
		}
	}
	for _, want := range legacyStockSchemaHashes[key] {
		if digest == want {
			return true
		}
	}
	return false
}

// ResolveLegacyStockSchema returns a copy of current when persisted exactly
// matches a registered prior-stock schema for name; otherwise it returns persisted
// unchanged. Neither input is mutated. Callers pass the persisted DB schema and
// the current factory schema for the same tool in the requested language, so a
// recognized stock row resolves to the corrected stock schema in the right
// language — exactly what a fresh install would advertise.
func ResolveLegacyStockSchema(name string, persisted, current map[string]any) map[string]any {
	if persisted == nil || current == nil {
		return persisted
	}
	known := legacyStockSchemaHashes[name]
	if len(known) == 0 {
		return persisted
	}
	encoded, err := json.Marshal(persisted)
	if err != nil {
		return persisted
	}
	sum := sha256.Sum256(encoded)
	digest := hex.EncodeToString(sum[:])
	for _, want := range known {
		if digest == want {
			return cloneToolSchema(current)
		}
	}
	return persisted
}
