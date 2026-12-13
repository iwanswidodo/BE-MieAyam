package main

import (
 "context"
 "database/sql"
 "encoding/json"
 "errors"
 "fmt"
 "io"
 "log"
 "net/http"
 "os"
 "path/filepath"
 "strconv"
 "strings"
 "time"

 _ "github.com/jackc/pgx/v5/stdlib"
)

type Product struct {
 ID int64 `json:"id"`
 Name string `json:"name"`
 Category string `json:"category"`
 Variant string `json:"variant,omitempty"`
 Description string `json:"description,omitempty"`
 Price int64 `json:"price"`
 ImageURL string `json:"imageUrl,omitempty"`
 Active bool `json:"active"`
 CreatedAt time.Time `json:"createdAt"`
 UpdatedAt time.Time `json:"updatedAt"`
}
type productInput struct {
 Name string `json:"name"`
 Category string `json:"category"`
 Variant string `json:"variant"`
 Description string `json:"description"`
 Price int64 `json:"price"`
 Active *bool `json:"active"`
}
type server struct { db *sql.DB; uploadDir string; authSecret []byte }

const productColumns = "id,name,category,variant,description,price,image_url,active,created_at,updated_at"

func main() {
 dsn:=os.Getenv("DATABASE_URL")
 if dsn=="" { log.Fatal("DATABASE_URL is required") }
 db,err:=sql.Open("pgx",dsn); if err!=nil { log.Fatal(err) }; defer db.Close()
 db.SetMaxOpenConns(10); db.SetMaxIdleConns(5); db.SetConnMaxLifetime(30*time.Minute)
 ctx,cancel:=context.WithTimeout(context.Background(),10*time.Second); defer cancel()
 if err=db.PingContext(ctx); err!=nil { log.Fatalf("connect database: %v",err) }
 if err=migrate(db); err!=nil { log.Fatalf("database migration: %v",err) }
 if err=seedProducts(db); err!=nil { log.Fatalf("seed products: %v",err) }
 if err=ensureAdmin(db); err!=nil { log.Fatalf("admin bootstrap: %v",err) }
 if err=ensureCashier(db); err!=nil { log.Fatalf("cashier bootstrap: %v",err) }
 uploadDir:=envOr("UPLOAD_DIR","uploads")
 if err=os.MkdirAll(uploadDir,0755); err!=nil { log.Fatal(err) }
 secret:=os.Getenv("AUTH_SECRET"); if len(secret)<32 { log.Fatal("AUTH_SECRET must be at least 32 characters") }
 s:=&server{db:db,uploadDir:uploadDir,authSecret:[]byte(secret)}
 mux:=http.NewServeMux()
 mux.HandleFunc("GET /api/health",s.health)
 mux.HandleFunc("POST /api/admin/login",s.login)
 mux.HandleFunc("POST /api/cashier/login",s.cashierLogin)
 mux.Handle("POST /api/transactions/sync",s.requireCashier(http.HandlerFunc(s.syncTransactions)))
 mux.HandleFunc("GET /api/products",s.listProducts)
 mux.Handle("POST /api/products",s.requireAdmin(http.HandlerFunc(s.createProduct)))
 mux.HandleFunc("GET /api/products/{id}",s.getProduct)
 mux.Handle("PUT /api/products/{id}",s.requireAdmin(http.HandlerFunc(s.updateProduct)))
 mux.Handle("DELETE /api/products/{id}",s.requireAdmin(http.HandlerFunc(s.deleteProduct)))
 mux.Handle("POST /api/products/{id}/image",s.requireAdmin(http.HandlerFunc(s.uploadProductImage)))
 mux.Handle("/uploads/",http.StripPrefix("/uploads/",http.FileServer(http.Dir(uploadDir))))
 addr:=envOr("APP_ADDR",":8080")
 log.Printf("BE-MieAyam listening on %s",addr)
 log.Fatal(http.ListenAndServe(addr,cors(mux)))
}
func migrate(db *sql.DB) error {
 _,err:=db.Exec(`CREATE TABLE IF NOT EXISTS products (
 id BIGSERIAL PRIMARY KEY,
 name TEXT NOT NULL,
 category TEXT NOT NULL,
 variant TEXT NOT NULL DEFAULT '',
 description TEXT NOT NULL DEFAULT '',
 price BIGINT NOT NULL CHECK(price >= 0),
 image_url TEXT NOT NULL DEFAULT '',
 active BOOLEAN NOT NULL DEFAULT TRUE,
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
 );
 CREATE INDEX IF NOT EXISTS idx_products_active_category ON products(active,category);
 CREATE TABLE IF NOT EXISTS cashiers (id BIGSERIAL PRIMARY KEY, username TEXT NOT NULL UNIQUE, password_hash TEXT NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW());
 CREATE TABLE IF NOT EXISTS transactions (id BIGSERIAL PRIMARY KEY, client_transaction_id TEXT NOT NULL UNIQUE, cashier_id BIGINT NOT NULL REFERENCES cashiers(id), client_created_at TIMESTAMPTZ NOT NULL, synced_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), subtotal BIGINT NOT NULL CHECK(subtotal >= 0), total BIGINT NOT NULL CHECK(total >= 0), payment_method TEXT NOT NULL CHECK(payment_method = 'cash'), amount_received BIGINT NOT NULL CHECK(amount_received >= 0), change_amount BIGINT NOT NULL CHECK(change_amount >= 0), payload_hash TEXT NOT NULL);
 CREATE INDEX IF NOT EXISTS idx_transactions_synced_at ON transactions(synced_at);
 CREATE TABLE IF NOT EXISTS transaction_items (id BIGSERIAL PRIMARY KEY, transaction_id BIGINT NOT NULL REFERENCES transactions(id) ON DELETE CASCADE, product_id BIGINT NOT NULL REFERENCES products(id), product_name TEXT NOT NULL, unit_price BIGINT NOT NULL CHECK(unit_price >= 0), quantity INTEGER NOT NULL CHECK(quantity > 0), line_total BIGINT NOT NULL CHECK(line_total >= 0));`)
 return err
}
func seedProducts(db *sql.DB) error {
 var count int
 if err:=db.QueryRow("SELECT COUNT(*) FROM products").Scan(&count); err!=nil { return err }
 if count>0 { return nil }
 type seed struct { name,category,variant string; price int64 }
 items:=[]seed{
  {"Mie Ayam Original","Mie Ayam","Normal",17000},{"Mie Ayam Original","Mie Ayam","Jumbo",22000},
  {"Mie Yamin","Mie Ayam","Normal",17000},{"Mie Yamin","Mie Ayam","Jumbo",22000},
  {"Mie Ayam Chilli Oil","Mie Ayam","Normal",18000},{"Mie Ayam Chilli Oil","Mie Ayam","Jumbo",23000},
  {"Mie Jebew Manis","Mie Jebew","Level 0–2",10000},{"Mie Jebew Manis","Mie Jebew","Level 3–5",11000},{"Mie Jebew Manis","Mie Jebew","Level 6–8",12000},{"Mie Jebew Manis","Mie Jebew","Level 9–10",13000},
  {"Mie Jebew Asin","Mie Jebew","Level 0–2",10000},{"Mie Jebew Asin","Mie Jebew","Level 3–5",11000},{"Mie Jebew Asin","Mie Jebew","Level 6–8",12000},{"Mie Jebew Asin","Mie Jebew","Level 9–10",13000},
  {"Pangsit Chilli Oil","Pangsit","",16000},{"Pangsit Kuah","Pangsit","",14000},{"Es Teh","Minuman","",4000},
  {"Bakso (isi 2 buah)","Add On","",5000},{"Pangsit Rebus (isi 2 buah)","Add On","",5000},{"Komplit (Bakso + Pangsit)","Add On","",9000},
  {"Saos","Add On","",1000},{"Sambal 1 Sachet","Add On","",2000},{"Extra Ayam","Add On","",5000},{"Pangsit Goreng","Add On","",1000},{"Extra Chilli Oil","Add On","",2000},
 }
 tx,err:=db.Begin(); if err!=nil{return err}; defer tx.Rollback()
 for _,p:=range items { if _,err=tx.Exec("INSERT INTO products(name,category,variant,price) VALUES($1,$2,$3,$4)",p.name,p.category,p.variant,p.price);err!=nil{return err} }
 return tx.Commit()
}
func (s *server) health(w http.ResponseWriter,r *http.Request) {
 if err:=s.db.PingContext(r.Context()); err!=nil { writeError(w,503,"database unavailable"); return }
 writeJSON(w,200,map[string]string{"status":"UP","app":"BE-MieAyam","database":"UP"})
}
func (s *server) listProducts(w http.ResponseWriter,r *http.Request) {
 q:="SELECT "+productColumns+" FROM products"; args:=[]any{}; clauses:=[]string{}
 if r.URL.Query().Get("all")!="true" { clauses=append(clauses,"active=TRUE") }
 if c:=strings.TrimSpace(r.URL.Query().Get("category")); c!="" { args=append(args,c); clauses=append(clauses,fmt.Sprintf("category=$%d",len(args))) }
 if len(clauses)>0 { q+=" WHERE "+strings.Join(clauses," AND ") }
 q+=" ORDER BY category,name,variant,id"
 rows,err:=s.db.QueryContext(r.Context(),q,args...); if err!=nil { writeError(w,500,"could not load products"); return }; defer rows.Close()
 products:=[]Product{}
 for rows.Next() { p,e:=scanProduct(rows); if e!=nil { writeError(w,500,"could not read products"); return }; products=append(products,p) }
 if err=rows.Err(); err!=nil { writeError(w,500,"could not read products"); return }
 writeJSON(w,200,products)
}
func (s *server) getProduct(w http.ResponseWriter,r *http.Request) {
 id,ok:=productID(w,r); if !ok{return}
 p,err:=scanProduct(s.db.QueryRowContext(r.Context(),"SELECT "+productColumns+" FROM products WHERE id=$1",id))
 if errors.Is(err,sql.ErrNoRows) { writeError(w,404,"product not found"); return }; if err!=nil { writeError(w,500,"could not load product"); return }; writeJSON(w,200,p)
}
func (s *server) createProduct(w http.ResponseWriter,r *http.Request) {
 var in productInput; if decodeJSON(r,&in)!=nil { writeError(w,400,"invalid JSON body"); return }; if validate(in)!=nil { writeError(w,400,validate(in).Error()); return }
 active:=true; if in.Active!=nil {active=*in.Active}
 q:="INSERT INTO products(name,category,variant,description,price,active) VALUES($1,$2,$3,$4,$5,$6) RETURNING "+productColumns
 p,err:=scanProduct(s.db.QueryRowContext(r.Context(),q,strings.TrimSpace(in.Name),strings.TrimSpace(in.Category),strings.TrimSpace(in.Variant),strings.TrimSpace(in.Description),in.Price,active))
 if err!=nil {writeError(w,500,"could not create product");return}; writeJSON(w,201,p)
}
func (s *server) updateProduct(w http.ResponseWriter,r *http.Request) {
 id,ok:=productID(w,r);if !ok{return}
 var in productInput;if decodeJSON(r,&in)!=nil {writeError(w,400,"invalid JSON body");return};if e:=validate(in);e!=nil {writeError(w,400,e.Error());return}
 active:=true;if in.Active!=nil {active=*in.Active}
 q:="UPDATE products SET name=$1,category=$2,variant=$3,description=$4,price=$5,active=$6,updated_at=NOW() WHERE id=$7 RETURNING "+productColumns
 p,err:=scanProduct(s.db.QueryRowContext(r.Context(),q,strings.TrimSpace(in.Name),strings.TrimSpace(in.Category),strings.TrimSpace(in.Variant),strings.TrimSpace(in.Description),in.Price,active,id))
 if errors.Is(err,sql.ErrNoRows) {writeError(w,404,"product not found");return};if err!=nil {writeError(w,500,"could not update product");return};writeJSON(w,200,p)
}
func (s *server) deleteProduct(w http.ResponseWriter,r *http.Request) {
 id,ok:=productID(w,r);if !ok{return}
 res,err:=s.db.ExecContext(r.Context(),"UPDATE products SET active=FALSE,updated_at=NOW() WHERE id=$1",id);if err!=nil {writeError(w,500,"could not deactivate product");return}
 n,_:=res.RowsAffected();if n==0 {writeError(w,404,"product not found");return};w.WriteHeader(204)
}
func (s *server) uploadProductImage(w http.ResponseWriter,r *http.Request) {
 id,ok:=productID(w,r);if !ok{return}
 var exists int;err:=s.db.QueryRowContext(r.Context(),"SELECT 1 FROM products WHERE id=$1",id).Scan(&exists)
 if errors.Is(err,sql.ErrNoRows) {writeError(w,404,"product not found");return};if err!=nil {writeError(w,500,"could not find product");return}
 r.Body=http.MaxBytesReader(w,r.Body,5<<20);if err=r.ParseMultipartForm(5<<20);err!=nil {writeError(w,400,"image must be 5 MB or smaller");return}
 file,header,err:=r.FormFile("image");if err!=nil {writeError(w,400,"multipart field 'image' is required");return};defer file.Close()
 ext:=strings.ToLower(filepath.Ext(header.Filename));if ext!=".jpg"&&ext!=".jpeg"&&ext!=".png" {writeError(w,400,"only JPG and PNG images are supported");return}
 name:=fmt.Sprintf("product-%d-%d%s",id,time.Now().UnixNano(),ext);path:=filepath.Join(s.uploadDir,name)
 dst,err:=os.Create(path);if err!=nil {writeError(w,500,"could not save image");return}
 if _,err=io.Copy(dst,file);err!=nil {dst.Close();os.Remove(path);writeError(w,500,"could not save image");return};if err=dst.Close();err!=nil {os.Remove(path);writeError(w,500,"could not save image");return}
 imageURL:="/uploads/"+name
 if _,err=s.db.ExecContext(r.Context(),"UPDATE products SET image_url=$1,updated_at=NOW() WHERE id=$2",imageURL,id);err!=nil {os.Remove(path);writeError(w,500,"could not attach image");return}
 writeJSON(w,200,map[string]string{"imageUrl":imageURL})
}
type scanner interface{Scan(...any)error}
func scanProduct(row scanner)(Product,error){var p Product;err:=row.Scan(&p.ID,&p.Name,&p.Category,&p.Variant,&p.Description,&p.Price,&p.ImageURL,&p.Active,&p.CreatedAt,&p.UpdatedAt);return p,err}
func validate(p productInput)error{if strings.TrimSpace(p.Name)==""{return errors.New("name is required")};if strings.TrimSpace(p.Category)==""{return errors.New("category is required")};if p.Price<0{return errors.New("price cannot be negative")};return nil}
func productID(w http.ResponseWriter,r *http.Request)(int64,bool){id,e:=strconv.ParseInt(r.PathValue("id"),10,64);if e!=nil||id<1{writeError(w,400,"invalid product id");return 0,false};return id,true}
func decodeJSON(r *http.Request,v any)error{defer r.Body.Close();return json.NewDecoder(r.Body).Decode(v)}
func writeJSON(w http.ResponseWriter,status int,v any){w.Header().Set("Content-Type","application/json");w.WriteHeader(status);_=json.NewEncoder(w).Encode(v)}
func writeError(w http.ResponseWriter,status int,msg string){writeJSON(w,status,map[string]string{"error":msg})}
func envOr(k,d string)string{if v:=os.Getenv(k);v!=""{return v};return d}
func cors(next http.Handler)http.Handler{return http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){origin:=os.Getenv("CORS_ORIGIN");if origin!=""{w.Header().Set("Access-Control-Allow-Origin",origin)};w.Header().Set("Access-Control-Allow-Methods","GET,POST,PUT,DELETE,OPTIONS");w.Header().Set("Access-Control-Allow-Headers","Content-Type,Authorization");if r.Method=="OPTIONS"{w.WriteHeader(204);return};next.ServeHTTP(w,r)})}
