package scenario

// Hunks for the journey scenario. Indentation uses spaces so previews render
// at a predictable width.

const bucketV1Diff = `
@@ -1,20 +1,25 @@
 package ratelimit

 import (
     "sync"
     "time"
 )

 // Bucket is a token bucket shared by all requests of one client.
 type Bucket struct {
     mu       sync.Mutex
-    tokens   int
+    tokens   float64
+    capacity float64
+    rate     float64 // tokens per second
+    last     time.Time
 }

-func (b *Bucket) Take() bool {
+// Take removes one token, refilling first from the time since the last call.
+func (b *Bucket) Take(now time.Time) bool {
     b.mu.Lock()
     defer b.mu.Unlock()
-    if b.tokens == 0 {
+    b.refill(now)
+    if b.tokens < 1 {
         return false
     }
     b.tokens--
     return true
 }
`

const bucketV2Diff = `
@@ -22,4 +22,11 @@ func (b *Bucket) Take(now time.Time) bool {
     b.tokens--
     return true
 }
+
+// refill adds tokens for the time elapsed since the last refill, up to capacity.
+func (b *Bucket) refill(now time.Time) {
+    elapsed := now.Sub(b.last).Seconds()
+    b.tokens = min(b.capacity, b.tokens+elapsed*b.rate)
+    b.last = now
+}
`

const bucketTestDiff = `
@@ -0,0 +1,24 @@
+package ratelimit
+
+import (
+    "testing"
+    "time"
+)
+
+func TestBucketTake(t *testing.T) {
+    t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
+    tests := []struct {
+        name   string
+        tokens float64
+        want   bool
+    }{
+        {"empty bucket refuses", 0, false},
+        {"one token allows", 1, true},
+    }
+    for _, tt := range tests {
+        b := &Bucket{tokens: tt.tokens, capacity: 5, last: t0}
+        if got := b.Take(t0); got != tt.want {
+            t.Errorf("%s: Take() = %v, want %v", tt.name, got, tt.want)
+        }
+    }
+}
`

const middlewareDiff = `
@@ -27,14 +27,15 @@ import (

 // RateLimit rejects requests from clients whose bucket is empty.
 func RateLimit(next http.Handler, store *ratelimit.Store) http.Handler {
     return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
         key := clientKey(r)
-        if !store.Bucket(key).Take() {
+        if !store.Bucket(key).Take(time.Now()) {
+            w.Header().Set("Retry-After", "1")
             http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
             return
         }
         next.ServeHTTP(w, r)
     })
 }

 func clientKey(r *http.Request) string {
`

const checkoutDirtyDiff = `
@@ -36,16 +36,21 @@ type Props = {

 export function CheckoutForm({ onSubmit }: Props) {
   const [name, setName] = useState("");
   const [postcode, setPostcode] = useState("");
+  const [error, setError] = useState<string | null>(null);

   function handleSubmit(e: FormEvent) {
     e.preventDefault();
-    onSubmit({ name, postcode });
+    if (!postcode.trim()) {
+      setError("Enter a postcode");
+      return;
+    }
+    onSubmit({ name, postcode: postcode.trim() });
   }

   return (
     <form onSubmit={handleSubmit}>
       <label htmlFor="name">Name</label>
       <input id="name" value={name} onChange={(e) => setName(e.target.value)} />
`

const longPathDiff = `
@@ -9,10 +9,10 @@ import { SubscriptionRenewalBanner } from "../SubscriptionRenewalBanner";

 describe("SubscriptionRenewalBanner", () => {
   it("shows the renewal date", () => {
     render(<SubscriptionRenewalBanner renewsOn="2027-01-10" />);
-    expect(screen.getByText(/renews on/i)).toBeInTheDocument();
+    expect(screen.getByText("Renews on 10 January 2027")).toBeInTheDocument();
   });
 });
`

const postcodeDiff = `
@@ -0,0 +1,9 @@
+const UK_POSTCODE = /^[A-Z]{1,2}\d[A-Z\d]? ?\d[A-Z]{2}$/i;
+
+export function isValidPostcode(value: string): boolean {
+  return UK_POSTCODE.test(value.trim());
+}
+
+export function normalisePostcode(value: string): string {
+  return value.trim().toUpperCase().replace(/\s+/g, " ");
+}
`

const postcodeTestDiff = `
@@ -0,0 +1,11 @@
+import { isValidPostcode } from "./postcode";
+
+describe("isValidPostcode", () => {
+  it("accepts a valid postcode", () => {
+    expect(isValidPostcode("SW1A 1AA")).toBe(true);
+  });
+
+  it("rejects an empty value", () => {
+    expect(isValidPostcode("")).toBe(false);
+  });
+});
`

const clientTimeoutDiff = `
@@ -15,10 +15,10 @@ type Client struct {

 func NewClient(baseURL string) *Client {
     return &Client{
         baseURL: baseURL,
-        http:    &http.Client{Timeout: 5 * time.Second},
+        http:    &http.Client{Timeout: 15 * time.Second},
     }
 }
`

const rateLimitConfigDiff = `
@@ -0,0 +1,4 @@
+ratelimit:
+  enabled: true
+  capacity: 20
+  refill_per_second: 5
`

const checkoutLayoutDiff = `
@@ -52,6 +52,8 @@ export function CheckoutForm({ onSubmit }: Props) {
   return (
-    <form onSubmit={handleSubmit}>
+    <form className="checkout-form" onSubmit={handleSubmit}>
+      <h2>Delivery details</h2>
       <label htmlFor="name">Name</label>
`

const installDocDiff = `
@@ -3,7 +3,7 @@
 ## Requirements

-- Go 1.25 or newer
+- Go 1.27 or newer
 - Git 2.40 or newer
`

const terraformPinDiff = `
@@ -14,7 +14,7 @@ jobs:
       - uses: hashicorp/setup-terraform@v3
         with:
-          terraform_version: 1.9.x
+          terraform_version: 1.9.8
       - run: terraform init -input=false
`
