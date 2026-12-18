import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.time.Duration;

// java Catalog.java <service> with EAC_TOKEN in the process environment
public class Catalog {
    public static void main(String[] args) throws Exception {
        String token = System.getenv("EAC_TOKEN");
        if (args.length != 1 || !args[0].matches("[A-Za-z0-9_-]{1,64}") || token == null) {
            throw new IllegalArgumentException("Expected service and EAC_TOKEN");
        }
        var request = HttpRequest.newBuilder(URI.create("http://127.0.0.1:19090/v1/catalog/" + args[0]))
                .timeout(Duration.ofSeconds(8))
                .header("Authorization", "Bearer " + token).GET().build();
        var response = HttpClient.newHttpClient().send(request, HttpResponse.BodyHandlers.ofString());
        if (response.statusCode() != 200) throw new IllegalStateException("HTTP " + response.statusCode());
        System.out.println(response.body());
    }
}
