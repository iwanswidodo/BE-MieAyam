package main

import (
 "crypto/sha256"
 "database/sql"
 "encoding/hex"
 "encoding/json"
 "errors"
 "fmt"
 "math"
 "net/http"
 "strconv"
 "strings"
 "time"
)

type cashierIDContextKey struct{}
type syncRequest struct { Transactions []syncTransaction `json:"transactions"` }
type syncTransaction struct {
 ID string `json:"id"`; CreatedAt string `json:"createdAt"`; Items []syncItem `json:"items"`
 Subtotal int64 `json:"subtotal"`; Total int64 `json:"total"`; PaymentMethod string `json:"paymentMethod"`
 AmountReceived int64 `json:"amountReceived"`; Change int64 `json:"change"`
}
type syncItem struct { ProductID string `json:"productId"`; Name string `json:"name"`; UnitPrice int64 `json:"unitPrice"`; Quantity int64 `json:"quantity"` }
type syncResult struct { ID string `json:"id"`; Status string `json:"status"`; ServerID int64 `json:"serverId,omitempty"`; SyncedAt *time.Time `json:"syncedAt,omitempty"`; Error *syncError `json:"error,omitempty"` }
type syncError struct { Code string `json:"code"`; Message string `json:"message"` }
var errIdempotencyConflict=errors.New("transaction ID already exists with a different payload")

func (s *server) syncTransactions(w http.ResponseWriter,r *http.Request) {
 r.Body=http.MaxBytesReader(w,r.Body,2<<20); dec:=json.NewDecoder(r.Body); dec.DisallowUnknownFields()
 var req syncRequest; if err:=dec.Decode(&req); err!=nil { writeError(w,400,"invalid JSON body"); return }
 if len(req.Transactions)<1 || len(req.Transactions)>100 { writeError(w,400,"transactions must contain between 1 and 100 items"); return }
 cashierID,ok:=r.Context().Value(cashierIDContextKey{}).(string); if !ok {writeError(w,401,"cashier authentication required");return}
 results:=make([]syncResult,0,len(req.Transactions)); seen:=map[string]bool{}
 for _,tx:=range req.Transactions {
  out:=syncResult{ID:tx.ID}; if seen[tx.ID] {out.Status="rejected";out.Error=&syncError{"DUPLICATE_BATCH_ID","transaction ID appears more than once in this batch"};results=append(results,out);continue};seen[tx.ID]=true
  id,at,status,err:=s.storeTransaction(r,tx,cashierID)
  if err!=nil {out.Status="rejected";code:="VALIDATION_ERROR";if errors.Is(err,errIdempotencyConflict){code="IDEMPOTENCY_CONFLICT"}else if strings.HasPrefix(err.Error(),"database:"){code="DATABASE_ERROR"};out.Error=&syncError{code,err.Error()}} else {out.Status=status;out.ServerID=id;out.SyncedAt=&at}
  results=append(results,out)
 }
 writeJSON(w,200,map[string]any{"results":results})
}

func (s *server) storeTransaction(r *http.Request,tx syncTransaction,cashierID string)(int64,time.Time,string,error) {
 createdAt,err:=time.Parse(time.RFC3339Nano,tx.CreatedAt);if err!=nil{return 0,time.Time{},"",errors.New("createdAt must be RFC3339")}
 if strings.TrimSpace(tx.ID)=="" || len(tx.ID)>128{return 0,time.Time{},"",errors.New("id is required and must be at most 128 characters")}
 if tx.PaymentMethod!="cash"{return 0,time.Time{},"",errors.New("paymentMethod must be cash")}
 if len(tx.Items)<1 || len(tx.Items)>100{return 0,time.Time{},"",errors.New("items must contain between 1 and 100 entries")}
 var subtotal int64
 for _,it:=range tx.Items {
  pid,e:=strconv.ParseInt(it.ProductID,10,64);if e!=nil||pid<1{return 0,time.Time{},"",errors.New("productId must be a positive numeric ID")}
  if strings.TrimSpace(it.Name)=="" || len(it.Name)>300{return 0,time.Time{},"",errors.New("item name is required and must be at most 300 characters")}
  if it.UnitPrice<0 || it.Quantity<1 || it.Quantity>10000{return 0,time.Time{},"",errors.New("unitPrice must be non-negative and quantity must be positive")}
  if it.UnitPrice>0 && it.Quantity>math.MaxInt64/it.UnitPrice{return 0,time.Time{},"",errors.New("item amount overflow")}
  line:=it.UnitPrice*it.Quantity;if subtotal>math.MaxInt64-line{return 0,time.Time{},"",errors.New("subtotal overflow")};subtotal+=line
 }
 if subtotal!=tx.Subtotal || tx.Total!=subtotal{return 0,time.Time{},"",errors.New("subtotal and total must equal the sum of item amounts")}
 if tx.AmountReceived<tx.Total || tx.Change!=tx.AmountReceived-tx.Total{return 0,time.Time{},"",errors.New("amountReceived or change is invalid")}
 canonical,err:=json.Marshal(tx);if err!=nil{return 0,time.Time{},"",err};sum:=sha256.Sum256(canonical);hash:=hex.EncodeToString(sum[:])
 dbtx,err:=s.db.BeginTx(r.Context(),nil);if err!=nil{return 0,time.Time{},"",fmt.Errorf("database: %w",err)};defer dbtx.Rollback()

 // Serialize attempts for the same client transaction ID. The lock is scoped
 // to this transaction and prevents concurrent retries racing the unique key.
 if _,err=dbtx.ExecContext(r.Context(),"SELECT pg_advisory_xact_lock(hashtext($1))",tx.ID);err!=nil{return 0,time.Time{},"",fmt.Errorf("database: %w",err)}
 var existingID int64;var existingHash string;var existingAt time.Time
 err=dbtx.QueryRowContext(r.Context(),"SELECT id,payload_hash,synced_at FROM transactions WHERE client_transaction_id=$1",tx.ID).Scan(&existingID,&existingHash,&existingAt)
 if err==nil {if existingHash!=hash{return 0,time.Time{},"",errIdempotencyConflict};return existingID,existingAt,"already_synced",nil}
 if !errors.Is(err,sql.ErrNoRows){return 0,time.Time{},"",fmt.Errorf("database: %w",err)}
 cashierNumeric,e:=strconv.ParseInt(cashierID,10,64);if e!=nil{return 0,time.Time{},"",errors.New("invalid cashier identity")}
 var serverID int64;var syncedAt time.Time
 err=dbtx.QueryRowContext(r.Context(),`INSERT INTO transactions(client_transaction_id,cashier_id,client_created_at,subtotal,total,payment_method,amount_received,change_amount,payload_hash) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id,synced_at`,tx.ID,cashierNumeric,createdAt,tx.Subtotal,tx.Total,tx.PaymentMethod,tx.AmountReceived,tx.Change,hash).Scan(&serverID,&syncedAt)
 if err!=nil{return 0,time.Time{},"",fmt.Errorf("database: %w",err)}
 for _,it:=range tx.Items {
  pid,_:=strconv.ParseInt(it.ProductID,10,64);var exists int
  if e=dbtx.QueryRowContext(r.Context(),"SELECT 1 FROM products WHERE id=$1",pid).Scan(&exists);e!=nil {if errors.Is(e,sql.ErrNoRows){return 0,time.Time{},"",fmt.Errorf("product %s does not exist",it.ProductID)};return 0,time.Time{},"",fmt.Errorf("database: %w",e)}
  _,err=dbtx.ExecContext(r.Context(),`INSERT INTO transaction_items(transaction_id,product_id,product_name,unit_price,quantity,line_total) VALUES($1,$2,$3,$4,$5,$6)`,serverID,pid,it.Name,it.UnitPrice,it.Quantity,it.UnitPrice*it.Quantity)
  if err!=nil{return 0,time.Time{},"",fmt.Errorf("database: %w",err)}
 }
 if err=dbtx.Commit();err!=nil{return 0,time.Time{},"",fmt.Errorf("database: %w",err)}
 return serverID,syncedAt,"synced",nil
}
