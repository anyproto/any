package server

// accessRule is what a caller must hold to call a route.
type accessRule uint8

const (
	accessUnset accessRule = iota // no rule: never valid in the table
	accessPublic
	// accessAnyToken admits every valid token, also a limited key: one that
	// holds chosen spaces, each to read or to write.
	accessAnyToken
	// accessSpaceRead and accessSpaceWrite admit a limited key that holds the
	// permission on the route's space. The tech space is never one of its
	// spaces, "all spaces" included.
	accessSpaceRead
	accessSpaceWrite
	// accessFull refuses every limited key. It guards what spans spaces,
	// changes who has access, returns key material or tells about this device.
	accessFull
	// accessControl needs the owner's credential: the control token on a
	// managed server, the owner's own token on a standalone one. Neither a
	// limited key nor another full-access key replaces it.
	accessControl
)

// keyLimit narrows what a limited key gets from a route that admits it.
type keyLimit uint8

const (
	limitNone keyLimit = iota
	// limitSpaceInfo: the reply has no `push` and no `settings`, and names
	// a parentSpaceId only when it is one of the key's spaces.
	limitSpaceInfo
	// limitOwnSpaces: the reply lists the key's spaces only, each under
	// limitSpaceInfo.
	limitOwnSpaces
	// limitOrdinarySpace: the body sets no parentSpaceId, no anySpaceType and
	// no spaceType but any.space. The space joins the key's own; the reply is
	// under limitSpaceInfo.
	limitOrdinarySpace
	// limitOwnApp: the body sets the `version` of the key's own app under
	// `apps` and nothing else. A null there would uninstall the app.
	limitOwnApp
)

// routeAccess is the access rule of one route.
type routeAccess struct {
	rule  accessRule
	limit keyLimit
	// spaceIn is the request field that names the space of a space rule,
	// written "body.x". Empty: the :spaceId of the path.
	spaceIn string
}

// routeAccessRules gives every route its access rule, keyed "METHOD
// <registered pattern>"; checkToken goes by it. To add a route, judge what
// its handler does, not its method; in doubt, be stricter.
var routeAccessRules = map[string]routeAccess{
	// The server and the login.
	"GET /v1/health":          {rule: accessPublic},
	"POST /v1/shutdown":       {rule: accessControl},
	"GET /v1/openapi.json":    {rule: accessAnyToken},
	"GET /v1/auth":            {rule: accessFull},
	"POST /v1/auth":           {rule: accessControl},
	"DELETE /v1/auth":         {rule: accessControl},
	"DELETE /v1/auth/login":   {rule: accessControl},
	"POST /v1/tokens":         {rule: accessControl},
	"GET /v1/local-discovery": {rule: accessFull},
	"PUT /v1/local-discovery": {rule: accessControl},
	"GET /v1/debug/p2p":       {rule: accessFull},

	// The account.
	"GET /v1/account":                   {rule: accessAnyToken},
	"PUT /v1/account/metadata":          {rule: accessFull},
	"PUT /v1/account/icon":              {rule: accessFull},
	"GET /v1/account/icon":              {rule: accessFull},
	"DELETE /v1/account/icon":           {rule: accessFull},
	"POST /v1/account/access-code":      {rule: accessFull},
	"GET /v1/account/limits":            {rule: accessFull},
	"POST /v1/account/deletion":         {rule: accessControl},
	"DELETE /v1/account/deletion":       {rule: accessControl},
	"GET /v1/identities":                {rule: accessFull},
	"GET /v1/identities/subscribe":      {rule: accessFull},
	"GET /v1/identities/:identity":      {rule: accessFull},
	"GET /v1/identities/:identity/icon": {rule: accessFull},
	"GET /v1/devices":                   {rule: accessFull},
	"POST /v1/devices/query":            {rule: accessFull},
	"POST /v1/devices/query/subscribe":  {rule: accessFull},
	"PUT /v1/devices/me":                {rule: accessAnyToken, limit: limitOwnApp},
	"POST /v1/devices/activate":         {rule: accessFull},
	"DELETE /v1/devices/:peerId":        {rule: accessFull},

	// What spans every space or belongs to this device.
	"GET /v1/datasets":                {rule: accessFull},
	"GET /v1/backlinks":               {rule: accessFull},
	"GET /v1/sync-status/subscribe":   {rule: accessFull},
	"GET /v1/files/cache":             {rule: accessFull},
	"POST /v1/files/cache/free":       {rule: accessFull},
	"POST /v1/files/cache/sweep":      {rule: accessFull},
	"POST /v1/events":                 {rule: accessFull},
	"GET /v1/events/subscribe":        {rule: accessFull},
	"GET /v1/processes":               {rule: accessFull},
	"POST /v1/processes":              {rule: accessFull},
	"POST /v1/processes/:id/progress": {rule: accessFull},
	"POST /v1/processes/:id/finish":   {rule: accessFull},
	"POST /v1/processes/:id/cancel":   {rule: accessFull},
	"POST /v1/push/token":             {rule: accessFull},
	"GET /v1/push/token":              {rule: accessFull},
	"DELETE /v1/push/token":           {rule: accessFull},
	"GET /v1/push/subscriptions":      {rule: accessFull},
	"GET /v1/local/meta":              {rule: accessFull},
	"GET /v1/local/collections":       {rule: accessFull},
	"PUT /v1/local/collections":       {rule: accessFull},
	"DELETE /v1/local/collections":    {rule: accessFull},
	"POST /v1/local/insert":           {rule: accessFull},
	"POST /v1/local/upsert":           {rule: accessFull},
	"POST /v1/local/update":           {rule: accessFull},
	"POST /v1/local/delete":           {rule: accessFull},
	"POST /v1/local/get":              {rule: accessFull},
	"POST /v1/local/query":            {rule: accessFull},
	"POST /v1/local/aggregate":        {rule: accessFull},
	"POST /v1/local/indexes":          {rule: accessFull},
	"GET /v1/local/export":            {rule: accessFull},
	"POST /v1/local/import":           {rule: accessFull},

	// The usecase catalog.
	"GET /v1/catalog":                   {rule: accessAnyToken},
	"GET /v1/catalog/:usecaseId":        {rule: accessAnyToken},
	"POST /v1/catalog/:usecaseId/setup": {rule: accessSpaceWrite, spaceIn: "body.spaceId"},

	// Spaces: the list, the space itself, joining and leaving.
	"GET /v1/spaces":                               {rule: accessAnyToken, limit: limitOwnSpaces},
	"POST /v1/spaces":                              {rule: accessAnyToken, limit: limitOrdinarySpace},
	"POST /v1/spaces/query":                        {rule: accessFull},
	"POST /v1/spaces/query/subscribe":              {rule: accessFull},
	"GET /v1/spaces/:spaceId":                      {rule: accessSpaceRead, limit: limitSpaceInfo},
	"PATCH /v1/spaces/:spaceId":                    {rule: accessSpaceWrite},
	"PATCH /v1/spaces/:spaceId/settings":           {rule: accessFull},
	"DELETE /v1/spaces/:spaceId":                   {rule: accessFull},
	"POST /v1/spaces/:spaceId/sync":                {rule: accessFull},
	"POST /v1/spaces/:spaceId/retry-push":          {rule: accessFull},
	"POST /v1/spaces/join":                         {rule: accessFull},
	"POST /v1/spaces/one-to-one":                   {rule: accessFull},
	"POST /v1/spaces/one-to-one/register-incoming": {rule: accessFull},
	"POST /v1/spaces/:spaceId/one-to-one/accept":   {rule: accessFull},
	"POST /v1/spaces/:spaceId/one-to-one/decline":  {rule: accessFull},
	"POST /v1/spaces/:spaceId/invite/accept":       {rule: accessFull},
	"POST /v1/spaces/:spaceId/invite/decline":      {rule: accessFull},
	"GET /v1/spaces/:spaceId/children":             {rule: accessFull},
	"GET /v1/children/:childId/members":            {rule: accessFull},
	"POST /v1/children/:childId/acl/remove":        {rule: accessFull},
	"POST /v1/children/:childId/acl/ownership":     {rule: accessFull},
	"DELETE /v1/children/:childId":                 {rule: accessFull},

	// Members, and who may become one.
	"GET /v1/spaces/:spaceId/members":              {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/members/me":           {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/members/subscribe":    {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/members/:identity":    {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/members/requests":     {rule: accessFull},
	"POST /v1/spaces/:spaceId/invites":             {rule: accessFull},
	"GET /v1/spaces/:spaceId/invites":              {rule: accessFull},
	"GET /v1/spaces/:spaceId/invites/:recordId":    {rule: accessFull},
	"DELETE /v1/spaces/:spaceId/invites":           {rule: accessFull},
	"DELETE /v1/spaces/:spaceId/invites/:recordId": {rule: accessFull},
	"POST /v1/spaces/:spaceId/guest-key":           {rule: accessFull},
	"DELETE /v1/spaces/:spaceId/guest-key":         {rule: accessFull},
	"POST /v1/spaces/:spaceId/acl/accept":          {rule: accessFull},
	"POST /v1/spaces/:spaceId/acl/decline":         {rule: accessFull},
	"POST /v1/spaces/:spaceId/acl/permissions":     {rule: accessFull},
	"POST /v1/spaces/:spaceId/acl/remove":          {rule: accessFull},
	"POST /v1/spaces/:spaceId/acl/add":             {rule: accessFull},
	"POST /v1/spaces/:spaceId/acl/ownership":       {rule: accessFull},
	"POST /v1/spaces/:spaceId/acl/self-remove":     {rule: accessFull},
	"POST /v1/spaces/:spaceId/acl/cancel-join":     {rule: accessFull},
	"POST /v1/spaces/:spaceId/acl/stop-sharing":    {rule: accessFull},

	// Objects, their history and links, search.
	"POST /v1/spaces/:spaceId/objects":                                                               {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/objects/query":                                                         {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/objects/query/subscribe":                                               {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/objects/aggregate":                                                     {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/objects/:objectId":                                                      {rule: accessSpaceRead},
	"DELETE /v1/spaces/:spaceId/objects/:objectId":                                                   {rule: accessSpaceWrite},
	"GET /v1/spaces/:spaceId/objects/:objectId/history":                                              {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/objects/:objectId/history/diff":                                         {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/objects/:objectId/history/:version":                                     {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/objects/:objectId/history/:version/datasets/:dataset/records/:recordId": {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/objects/:objectId/backlinks":                                            {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/objects/:objectId/links":                                                {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/search":                                                                {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/properties/:objectId":                                                   {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/properties/:objectId/set/:typeId":                                      {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/properties/:objectId/type/:typeId":                                     {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/properties/:objectId/collections/:collectionId":                        {rule: accessSpaceWrite},
	"DELETE /v1/spaces/:spaceId/properties/:objectId/collections/:collectionId":                      {rule: accessSpaceWrite},

	// The editor and chat. A read marker is a write: it syncs.
	"GET /v1/spaces/:spaceId/objects/:objectId/editor/:collection/markdown":            {rule: accessSpaceRead},
	"PUT /v1/spaces/:spaceId/objects/:objectId/editor/:collection/markdown":            {rule: accessSpaceWrite},
	"PATCH /v1/spaces/:spaceId/objects/:objectId/editor/:collection/markdown":          {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/objects/:objectId/editor/:collection/markdown/append":    {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/objects/:objectId/editor/:collection/blocks":             {rule: accessSpaceWrite},
	"PATCH /v1/spaces/:spaceId/objects/:objectId/editor/:collection/blocks/:blockId":   {rule: accessSpaceWrite},
	"DELETE /v1/spaces/:spaceId/objects/:objectId/editor/:collection/blocks/:blockId":  {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/objects/:objectId/chat/messages":                         {rule: accessSpaceWrite},
	"PATCH /v1/spaces/:spaceId/objects/:objectId/chat/messages/:msgId":                 {rule: accessSpaceWrite},
	"DELETE /v1/spaces/:spaceId/objects/:objectId/chat/messages/:msgId":                {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/objects/:objectId/chat/messages/:msgId/reactions/:emoji": {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/objects/:objectId/chat/read-all":                         {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/objects/:objectId/chat/messages/:msgId/read":             {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/objects/:objectId/chat/messages/:msgId/reactions-read":   {rule: accessSpaceWrite},
	"GET /v1/spaces/:spaceId/read-state/unread":                                        {rule: accessSpaceRead},

	// Dataset records.
	"POST /v1/spaces/:spaceId/query":                    {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/query/subscribe":          {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/aggregate":                {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/modify":                   {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/upsert":                   {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/delete-records":           {rule: accessSpaceWrite},
	"GET /v1/spaces/:spaceId/datasets":                  {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/datasets/query":           {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/datasets/query/subscribe": {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/datasets/aggregate":       {rule: accessSpaceRead},

	// Types and collections.
	"GET /v1/spaces/:spaceId/types":                                             {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/types":                                            {rule: accessSpaceWrite},
	"GET /v1/spaces/:spaceId/types/:typeId":                                     {rule: accessSpaceRead},
	"PATCH /v1/spaces/:spaceId/types/:typeId":                                   {rule: accessSpaceWrite},
	"DELETE /v1/spaces/:spaceId/types/:typeId":                                  {rule: accessSpaceWrite},
	"GET /v1/spaces/:spaceId/types/:typeId/properties":                          {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/types/:typeId/properties":                         {rule: accessSpaceWrite},
	"PATCH /v1/spaces/:spaceId/types/:typeId/properties/:propId":                {rule: accessSpaceWrite},
	"DELETE /v1/spaces/:spaceId/types/:typeId/properties/:propId":               {rule: accessSpaceWrite},
	"GET /v1/spaces/:spaceId/types/:typeId/parts":                               {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/types/:typeId/parts":                              {rule: accessSpaceWrite},
	"PATCH /v1/spaces/:spaceId/types/:typeId/parts/:partId":                     {rule: accessSpaceWrite},
	"DELETE /v1/spaces/:spaceId/types/:typeId/parts/:partId":                    {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/types/:typeId/parts/:partId/datasets":             {rule: accessSpaceWrite},
	"GET /v1/spaces/:spaceId/types/:typeId/datasets":                            {rule: accessSpaceRead},
	"PATCH /v1/spaces/:spaceId/types/:typeId/datasets/:defId":                   {rule: accessSpaceWrite},
	"DELETE /v1/spaces/:spaceId/types/:typeId/datasets/:defId":                  {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/types/:typeId/datasets/:defId/fields":             {rule: accessSpaceWrite},
	"PATCH /v1/spaces/:spaceId/types/:typeId/datasets/:defId/fields/:fieldId":   {rule: accessSpaceWrite},
	"DELETE /v1/spaces/:spaceId/types/:typeId/datasets/:defId/fields/:fieldId":  {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/types/:typeId/datasets/:defId/indexes":            {rule: accessSpaceWrite},
	"DELETE /v1/spaces/:spaceId/types/:typeId/datasets/:defId/indexes/:indexId": {rule: accessSpaceWrite},
	"GET /v1/spaces/:spaceId/collections":                                       {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/collections":                                      {rule: accessSpaceWrite},
	"GET /v1/spaces/:spaceId/collections/:collectionId":                         {rule: accessSpaceRead},
	"PATCH /v1/spaces/:spaceId/collections/:collectionId":                       {rule: accessSpaceWrite},
	"DELETE /v1/spaces/:spaceId/collections/:collectionId":                      {rule: accessSpaceWrite},
	"GET /v1/spaces/:spaceId/collections/:collectionId/properties":              {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/collections/:collectionId/properties":             {rule: accessSpaceWrite},
	"PATCH /v1/spaces/:spaceId/collections/:collectionId/properties/:propId":    {rule: accessSpaceWrite},
	"DELETE /v1/spaces/:spaceId/collections/:collectionId/properties/:propId":   {rule: accessSpaceWrite},

	// Bundles.
	"GET /v1/spaces/:spaceId/bundles":                     {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/bundles/:bundleId":           {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/bundles":                    {rule: accessSpaceWrite},
	"DELETE /v1/spaces/:spaceId/bundles/:bundleId":        {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/bundles/:bundleId/resolve":  {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/bundles/:bundleId/children": {rule: accessSpaceWrite},

	// Files. Pin, retry and offload change what this device stores or uploads.
	"POST /v1/spaces/:spaceId/objects/:objectId/files":                 {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/objects/:objectId/files/query":           {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/objects/:objectId/files/query/subscribe": {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/files":                                    {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/files/stats":                              {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/files/subscribe":                          {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/files/:fileId":                            {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/files/:fileId/content":                    {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/files/:fileId/status":                     {rule: accessSpaceRead},
	"POST /v1/spaces/:spaceId/files/:fileId/pin":                       {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/files/:fileId/retry":                     {rule: accessSpaceWrite},
	"POST /v1/spaces/:spaceId/files/:fileId/offload":                   {rule: accessSpaceWrite},
	"DELETE /v1/spaces/:spaceId/files/:fileId":                         {rule: accessSpaceWrite},

	// Sync status and diagnostics.
	"GET /v1/spaces/:spaceId/sync-status":                             {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/sync-status/objects/:objectId":           {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/sync-status/objects/:objectId/subscribe": {rule: accessSpaceRead},
	"GET /v1/spaces/:spaceId/sync-status/peers":                       {rule: accessFull},
	"GET /v1/spaces/:spaceId/debug":                                   {rule: accessFull},
	"GET /v1/spaces/:spaceId/debug/objects/:objectId":                 {rule: accessFull},

	// Outside /v1.
	"GET /ui":            {rule: accessFull},
	"GET /ui/":           {rule: accessFull},
	"GET /debug/pprof/*": {rule: accessFull},
}
