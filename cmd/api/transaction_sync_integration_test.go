package main

import (
 "bytes"
 "context"
 "database/sql"
 "encoding/json"
 "net/http"
 "net/http/httptest"
 "net/url"
 "os"
 "strconv"
 "strings"
 "testing"
 "time"

 _ "github.com/jackc/pgx/v5/stdlib"
)

func integrationServer(t *testing.T) (*server, int64) {
 t.Helper()
 dsn:=os.Getenv("DATABASE_URL")
 if dsn=="" { t.Skip("DATABASE_URL is not configured; PostgreSQL integration tests are opt-in") }
 parsed,err:=url.Parse(dsn)
 if err!=nil { t.Fatalf("parse DATABASE_URL: %v",err) }
 host:=strings.ToLower(parsed.Hostname())
 if host!="localhost" && host!="127.0.0.1" && host!="::1" {
  t.Fatalf("refusing integration test against non-local database host %q; use a dedicated local/test PostgreSQL database",host)
 }
 db,err:=sql.Open("pgx",dsn);if err!=nil{t.Fatal(err)}
 t.Cleanup(func(){db.Close()})
 ctx,cancel:=context.WithTimeout(context.Background(),10*time.Second);defer cancel()
 if err:=db.PingContext(ctx);err!=nil{t.Fatalf("ping postgres: %v",err)}
 if err:=migrate(db);err!=nil{t.Fatalf("migrate: %v",err)}
 if _,err:=db.Exec("TRUNCATE transaction_items, transactions, products, cashiers RESTART IDENTITY CASCADE");err!=nil{t.Fatalf("clean test tables: %v",err)}
 t.Setenv("CASHIER_USERNAME","integration-cashier")
 t.Setenv("CASHIER_PASSWORD","integration-password")
 if err:=ensureCashier(db);err!=nil{t.Fatalf("seed cashier: %v",err)}
 var productID int64
 if err:=db.QueryRow("INSERT INTO products(name,category,price) VALUES('Test Mie','Mie Ayam',10000) RETURNING id").Scan(&productID);err!=nil{t.Fatalf("seed product: %v",err)}
 return &server{db:db,authSecret:[]byte("integration-secret-at-least-32-bytes")},productID
}

func loginCashierToken(t *testing.T,s *server)string{
 t.Helper()
 body,_:=json.Marshal(loginInput{Username:"integration-cashier",Password:"integration-password"})
 req:=httptest.NewRequest(http.MethodPost,"/api/cashier/login",bytes.NewReader(body));rec:=httptest.NewRecorder();s.cashierLogin(rec,req)
 if rec.Code!=http.StatusOK{t.Fatalf("cashier login status=%d body=%s",rec.Code,rec.Body.String())}
 var got struct{Token string `json:"token"`}
 if err:=json.Unmarshal(rec.Body.Bytes(),&got);err!=nil{t.Fatal(err)}
 if got.Token==""{t.Fatal("login returned an empty token")}
 return got.Token
}

func TestPostgresCashierLoginAndTransactionSyncIdempotency(t *testing.T){
 s,productID:=integrationServer(t);token:=loginCashierToken(t,s)
 item:=syncItem{ProductID:jsonNumber(productID),Name:"Test Mie",UnitPrice:10000,Quantity:2}
 tx:=syncTransaction{ID:"local-integration-001",CreatedAt:time.Now().UTC().Format(time.RFC3339Nano),Items:[]syncItem{item},Subtotal:20000,Total:20000,PaymentMethod:"cash",AmountReceived:25000,Change:5000}
 send:=func(payload syncTransaction)*httptest.ResponseRecorder{
  t.Helper();body,_:=json.Marshal(syncRequest{Transactions:[]syncTransaction{payload}})
  req:=httptest.NewRequest(http.MethodPost,"/api/transactions/sync",bytes.NewReader(body));req.Header.Set("Authorization","Bearer "+token)
  rec:=httptest.NewRecorder();s.requireCashier(http.HandlerFunc(s.syncTransactions)).ServeHTTP(rec,req);return rec
 }
 first:=send(tx);if first.Code!=http.StatusOK{t.Fatalf("first sync status=%d body=%s",first.Code,first.Body.String())}
 var firstBody struct{Results []syncResult `json:"results"`}
 if err:=json.Unmarshal(first.Body.Bytes(),&firstBody);err!=nil{t.Fatal(err)}
 if len(firstBody.Results)!=1||firstBody.Results[0].Status!="synced"{t.Fatalf("unexpected first sync result: %s",first.Body.String())}
 second:=send(tx);var secondBody struct{Results []syncResult `json:"results"`}
 if err:=json.Unmarshal(second.Body.Bytes(),&secondBody);err!=nil{t.Fatal(err)}
 if len(secondBody.Results)!=1||secondBody.Results[0].Status!="already_synced"{t.Fatalf("retry was not idempotent: %s",second.Body.String())}
 tx.AmountReceived=30000;tx.Change=10000;conflict:=send(tx);var conflictBody struct{Results []syncResult `json:"results"`}
 if err:=json.Unmarshal(conflict.Body.Bytes(),&conflictBody);err!=nil{t.Fatal(err)}
 if len(conflictBody.Results)!=1||conflictBody.Results[0].Status!="rejected"||conflictBody.Results[0].Error==nil||conflictBody.Results[0].Error.Code!="IDEMPOTENCY_CONFLICT"{t.Fatalf("expected idempotency conflict: %s",conflict.Body.String())}
 var count int
 if err:=s.db.QueryRow("SELECT COUNT(*) FROM transactions WHERE client_transaction_id=$1",tx.ID).Scan(&count);err!=nil{t.Fatal(err)}
 if count!=1{t.Fatalf("expected exactly one persisted transaction, got %d",count)}
}

func TestTransactionSyncRejectsMissingAuthentication(t *testing.T){
 s,_:=integrationServer(t)
 req:=httptest.NewRequest(http.MethodPost,"/api/transactions/sync",bytes.NewBufferString(`{"transactions":[]}`))
 rec:=httptest.NewRecorder();s.requireCashier(http.HandlerFunc(s.syncTransactions)).ServeHTTP(rec,req)
 if rec.Code!=http.StatusUnauthorized{t.Fatalf("expected 401, got %d: %s",rec.Code,rec.Body.String())}
}

func jsonNumber(id int64)string{return strconv.FormatInt(id,10)}
